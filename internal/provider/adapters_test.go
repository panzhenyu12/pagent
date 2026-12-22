package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/responses"
	"google.golang.org/genai"
)

func TestResponsesChainingRequiresOfficialHost(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://gateway.invalid/v1")
	for _, tc := range []struct {
		base    string
		enabled bool
	}{
		{"", false}, {"https://api.openai.com/v1", true}, {"https://gateway.invalid/api.openai.com/v1", false}, {"https://api.openai.com.example.org", false},
	} {
		p, err := NewOpenAIResponsesProvider(OpenAIResponsesConfig{APIKey: "fake", BaseURL: tc.base, Model: "test"})
		if err != nil || p.enableChaining.Load() != tc.enabled {
			t.Fatal(tc.base, err)
		}
	}
}

func sampleTools() []ToolSpec {
	return []ToolSpec{
		{
			Name:        "rg_search",
			Description: "search files",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"}},"required":["pattern"]}`),
		},
		{
			Name:        "read_file",
			Description: "read file lines",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		},
	}
}

func TestOpenAIChat_RequestAndUsageNormalization(t *testing.T) {
	req := TurnRequest{
		SystemPrompt: "You are a helpful agent.",
		Tools:        sampleTools(),
		Messages: []Message{
			NewUserMessage("查超时"),
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{ID: "call_1", Name: "rg_search", Arguments: json.RawMessage(`{"pattern":"timeout"}`)},
					{ID: "call_2", Name: "read_file", Arguments: json.RawMessage(`{"path":"auth.md"}`)},
				},
			},
			NewToolResultsMessage([]ToolResult{
				{CallID: "call_1", ToolName: "rg_search", Content: "auth.md:2: 30s"},
				{CallID: "call_2", ToolName: "read_file", Content: "line1\nline2"},
			}),
		},
	}

	params, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatalf("buildOpenAIChatParams failed: %v", err)
	}
	// system(1) + user(1) + assistant(1) + 2 expanded tool messages = 5
	if len(params.Messages) != 5 {
		t.Fatalf("Messages len = %d, want 5", len(params.Messages))
	}
	if len(params.Tools) != 2 || params.Tools[0].Function.Name != "rg_search" || params.Tools[1].Function.Name != "read_file" {
		t.Fatalf("Tools order drifted: %+v", params.Tools)
	}

	// 验证 Usage 归一化：PromptTokens=1000 已含 CachedTokens=400，CompletionTokens=300 已含 Reasoning=120
	fakeComp := &openai.ChatCompletion{
		Choices: []openai.ChatCompletionChoice{{
			FinishReason: "stop",
			Message:      openai.ChatCompletionMessage{Content: "超时是 30s"},
		}},
		Usage: openai.CompletionUsage{
			PromptTokens:     1000,
			CompletionTokens: 300,
			PromptTokensDetails: openai.CompletionUsagePromptTokensDetails{
				CachedTokens: 400,
			},
			CompletionTokensDetails: openai.CompletionUsageCompletionTokensDetails{
				ReasoningTokens: 120,
			},
		},
	}
	resp, err := parseOpenAIChatResponse("deepseek-flash", req.SystemPrompt, fakeComp)
	if err != nil {
		t.Fatalf("parseOpenAIChatResponse failed: %v", err)
	}
	if resp.Usage.UncachedInput != 600 || resp.Usage.CacheRead != 400 || resp.Usage.Output != 300 || resp.Usage.Reasoning != 120 {
		t.Fatalf("unexpected chat usage normalization: %+v", resp.Usage)
	}
	if resp.StopReason != StopEndTurn || resp.Text != "超时是 30s" {
		t.Fatalf("unexpected parsed response: %+v", resp)
	}
}

func TestOpenAIResponses_ChainingAndCrossModelFallback(t *testing.T) {
	sys := "System A"
	sysHash := HashSystemPrompt(sys)

	// 场景 1：同厂商、同模型、同 SystemPrompt -> 触发 previous_response_id 增量续接
	sameProviderReq := TurnRequest{
		SystemPrompt: sys,
		Tools:        sampleTools(),
		Messages: []Message{
			NewUserMessage("查一下超时"),
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{ID: "call_1", Name: "rg_search", Arguments: json.RawMessage(`{"pattern":"timeout"}`)},
				},
				ProviderMeta: &ProviderMeta{
					Provider:         "openai_responses",
					Model:            "gpt-6.3-astra",
					ResponseID:       "resp_001",
					SystemPromptHash: sysHash,
				},
			},
			NewToolResultsMessage([]ToolResult{
				{CallID: "call_1", ToolName: "rg_search", Content: "30s"},
			}),
		},
	}

	chained, err := buildOpenAIResponsesParams("gpt-6.3-astra", true, sameProviderReq)
	if err != nil {
		t.Fatalf("buildOpenAIResponsesParams failed: %v", err)
	}
	if param.IsOmitted(chained.PreviousResponseID) || chained.PreviousResponseID.Value != "resp_001" {
		t.Fatalf("expected PreviousResponseID=resp_001, got %+v", chained.PreviousResponseID)
	}
	if len(chained.Input.OfInputItemList) != 1 {
		t.Fatalf("chained input should only contain the 1 new function_call_output, got %d", len(chained.Input.OfInputItemList))
	}

	// 场景 2：中途切到了 Anthropic，再切回 openai_responses -> 必须放弃 previous_response_id，回退全量重放！
	switchedReq := TurnRequest{
		SystemPrompt: sys,
		Messages: []Message{
			NewUserMessage("问 1"),
			{
				Role:    RoleAssistant,
				Content: "答 1 (GPT)",
				ProviderMeta: &ProviderMeta{
					Provider:         "openai_responses",
					Model:            "gpt-6.3-astra",
					ResponseID:       "resp_001",
					SystemPromptHash: sysHash,
				},
			},
			NewUserMessage("问 2"),
			{
				Role:    RoleAssistant,
				Content: "答 2 (Claude)",
				ProviderMeta: &ProviderMeta{
					Provider:         "anthropic",
					Model:            "deepseek-flash",
					SystemPromptHash: sysHash,
				},
			},
			NewUserMessage("问 3 (切回 GPT)"),
		},
	}

	replayed, err := buildOpenAIResponsesParams("gpt-6.3-astra", true, switchedReq)
	if err != nil {
		t.Fatalf("buildOpenAIResponsesParams fallback failed: %v", err)
	}
	if !param.IsOmitted(replayed.PreviousResponseID) {
		t.Fatalf("expected PreviousResponseID omitted after cross-provider switch, got %q", replayed.PreviousResponseID.Value)
	}
	if len(replayed.Input.OfInputItemList) != 5 {
		t.Fatalf("expected full replay of 5 items after model switch, got %d", len(replayed.Input.OfInputItemList))
	}

	// 场景 3：SystemPrompt 发生变化（例如 finishWithoutTools 附加收尾提示）-> 回退全量重放
	changedSysReq := sameProviderReq
	changedSysReq.SystemPrompt = sys + "\n[wrap up]"
	replayedSys, err := buildOpenAIResponsesParams("gpt-6.3-astra", true, changedSysReq)
	if err != nil {
		t.Fatal(err)
	}
	if !param.IsOmitted(replayedSys.PreviousResponseID) {
		t.Fatalf("expected PreviousResponseID omitted when SystemPrompt changed")
	}
	if len(replayedSys.Input.OfInputItemList) != 3 {
		t.Fatalf("expected full replay of 3 items, got %d", len(replayedSys.Input.OfInputItemList))
	}

	// 验证 Responses 真实 JSON 响应解析与 Usage 归一化（openai-go union 的 AsFunctionCall 依赖 JSON 原始负载）
	rawRespJSON := `{
		"id": "resp_002",
		"status": "completed",
		"output": [
			{
				"type": "message",
				"role": "assistant",
				"content": [{"type": "output_text", "text": "正在检索重试配置"}]
			},
			{
				"type": "function_call",
				"call_id": "fc_9",
				"name": "rg_search",
				"arguments": "{\"pattern\":\"retry\"}"
			}
		],
		"usage": {
			"input_tokens": 800,
			"input_tokens_details": {"cached_tokens": 300},
			"output_tokens": 250,
			"output_tokens_details": {"reasoning_tokens": 100},
			"total_tokens": 1050
		}
	}`
	var fakeResp responses.Response
	if err := json.Unmarshal([]byte(rawRespJSON), &fakeResp); err != nil {
		t.Fatalf("unmarshal fake responses JSON: %v", err)
	}
	parsed, err := parseOpenAIResponsesResponse("gpt-6.3-astra", sys, &fakeResp)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Usage.UncachedInput != 500 || parsed.Usage.CacheRead != 300 || parsed.Usage.Output != 250 || parsed.Usage.Reasoning != 100 {
		t.Fatalf("unexpected responses usage: %+v", parsed.Usage)
	}
	if parsed.Text != "正在检索重试配置" || parsed.ProviderMeta.ResponseID != "resp_002" || len(parsed.ToolCalls) != 1 || parsed.ToolCalls[0].ID != "fc_9" || parsed.ToolCalls[0].Name != "rg_search" {
		t.Fatalf("unexpected parsed responses turn: %+v", parsed)
	}
}

func TestAnthropic_CrossProviderIDSanitizationMergingAndUsage(t *testing.T) {
	req := TurnRequest{
		SystemPrompt: "Claude system prompt",
		Tools:        sampleTools(),
		Messages: []Message{
			NewUserMessage("查配置"),
			{
				Role:    RoleAssistant,
				Content: "我来查一下",
				ToolCalls: []ToolCall{
					// 模拟从异构厂商切换过来带非法字符 '.' 和 ':' 的 CallID
					{ID: "gemini.call:1", Name: "rg_search", Arguments: json.RawMessage(`{"pattern":"port"}`)},
				},
				ProviderMeta: &ProviderMeta{Provider: "gemini", Model: "gemini-2.5-flash"},
			},
			NewToolResultsMessage([]ToolResult{
				{CallID: "gemini.call:1", ToolName: "rg_search", Content: "file not found", IsError: true},
			}),
			// 紧随 RoleTool 之后的 RoleUser 应自动与 tool_result 合并为同 1 条 user 轮次
			NewUserMessage("请换个路径再试"),
		},
	}

	params, err := buildAnthropicParams("deepseek-flash", req)
	if err != nil {
		t.Fatalf("buildAnthropicParams failed: %v", err)
	}
	if len(params.System) != 1 || params.System[0].Text != "Claude system prompt" {
		t.Fatalf("expected top-level system block, got %+v", params.System)
	}
	// user(1) -> assistant(1) -> merged user[tool_result + text](1) = 3 条严格交替消息
	if len(params.Messages) != 3 {
		t.Fatalf("expected 3 alternating messages after merge, got %d", len(params.Messages))
	}
	if params.Messages[2].Role != anthropic.MessageParamRoleUser || len(params.Messages[2].Content) != 2 {
		t.Fatalf("expected merged user turn with 2 blocks, got role=%s len=%d", params.Messages[2].Role, len(params.Messages[2].Content))
	}

	// 验证序列化 JSON 中 tool_use.id 和 tool_result.tool_use_id 都被确定性清洗成 "gemini_call_1" 且严格匹配
	wireJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(wireJSON, []byte(`"id":"gemini_call_1"`)) || !bytes.Contains(wireJSON, []byte(`"tool_use_id":"gemini_call_1"`)) {
		t.Fatalf("expected sanitized matching IDs in wire JSON, got: %s", string(wireJSON))
	}

	// 验证 Anthropic 账单规则：InputTokens 不含 CacheRead / CacheWrite，三者独立相加
	fakeMsg := &anthropic.Message{
		StopReason: anthropic.StopReasonEndTurn,
		Content:    []anthropic.ContentBlockUnion{{Type: "text", Text: "端口是 8080"}},
		Usage: anthropic.Usage{
			InputTokens:              500,
			CacheReadInputTokens:     2000,
			CacheCreationInputTokens: 300,
			OutputTokens:             150,
		},
	}
	parsed, err := parseAnthropicResponse("deepseek-flash", req.SystemPrompt, fakeMsg)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Usage.UncachedInput != 500 || parsed.Usage.CacheRead != 2000 || parsed.Usage.CacheWrite != 300 || parsed.Usage.TotalInput() != 2800 || parsed.Usage.Output != 150 {
		t.Fatalf("unexpected anthropic usage: %+v", parsed.Usage)
	}
}

func TestGemini_ThoughtSignatureIsolationAndUsageNormalization(t *testing.T) {
	req := TurnRequest{
		SystemPrompt: "Gemini system prompt",
		Tools:        sampleTools(),
		Messages: []Message{
			NewUserMessage("步骤 1"),
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{
						ID:               "g_1",
						Name:             "rg_search",
						Arguments:        json.RawMessage(`{"pattern":"auth"}`),
						ThoughtSignature: []byte("sig-from-gemini"),
					},
				},
				ProviderMeta: &ProviderMeta{Provider: "gemini", Model: "gemini-2.5-flash"},
			},
			NewToolResultsMessage([]ToolResult{
				{CallID: "g_1", ToolName: "rg_search", Content: "matched"},
			}),
			// 模拟中途插入一段来自 OpenAI 的助手工具调用（即使带了脏签名也不应透传给 Gemini）
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{
						ID:               "call_openai",
						Name:             "read_file",
						Arguments:        json.RawMessage(`{"path":"auth.md"}`),
						ThoughtSignature: []byte("foreign-should-ignore"),
					},
				},
				ProviderMeta: &ProviderMeta{Provider: "openai_responses", Model: "gpt-6.3-astra"},
			},
			NewToolResultsMessage([]ToolResult{
				{CallID: "call_openai", ToolName: "read_file", Content: "permission denied", IsError: true},
			}),
		},
	}

	contents, cfg, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatalf("buildGeminiRequest failed: %v", err)
	}
	if cfg.SystemInstruction == nil || len(cfg.SystemInstruction.Parts) != 1 {
		t.Fatalf("expected SystemInstruction set")
	}
	if len(cfg.Tools) != 1 || len(cfg.Tools[0].FunctionDeclarations) != 2 {
		t.Fatalf("expected 2 FunctionDeclarations, got %+v", cfg.Tools)
	}
	// [1] 是同厂商 gemini，应保留 ThoughtSignature
	if string(contents[1].Parts[0].ThoughtSignature) != "sig-from-gemini" {
		t.Fatalf("expected gemini ThoughtSignature preserved, got %q", string(contents[1].Parts[0].ThoughtSignature))
	}
	// [3] 是异构 openai_responses，应忽略 ThoughtSignature
	if len(contents[3].Parts[0].ThoughtSignature) != 0 {
		t.Fatalf("expected foreign ThoughtSignature omitted, got %q", string(contents[3].Parts[0].ThoughtSignature))
	}
	// [4] 是 IsError=true 的 FunctionResponse，应填入 "error" 键
	fr := contents[4].Parts[0].FunctionResponse
	if fr == nil || fr.Name != "read_file" || fr.Response["error"] != "permission denied" {
		t.Fatalf("expected FunctionResponse with error key, got %+v", fr)
	}

	// 验证 Gemini 响应解析：跳过 Thought=true 内部思考文本 + 补齐空 CallID + Candidates+Thoughts 相加
	fakeResp := &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			FinishReason: genai.FinishReasonStop,
			Content: &genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{
					{Text: "internal chain of thought", Thought: true},
					{
						FunctionCall:     &genai.FunctionCall{Name: "rg_search", Args: map[string]any{"pattern": "deploy"}},
						ThoughtSignature: []byte("sig-next"),
					},
				},
			},
		}},
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount:        1000,
			CachedContentTokenCount: 300,
			CandidatesTokenCount:    200,
			ThoughtsTokenCount:      150,
		},
	}
	parsed, err := parseGeminiResponse("gemini-2.5-flash", req.SystemPrompt, fakeResp)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "" {
		t.Fatalf("Thought=true part must not leak into visible Text, got %q", parsed.Text)
	}
	if len(parsed.ToolCalls) != 1 || !strings.HasPrefix(parsed.ToolCalls[0].ID, "gemini_call_") || string(parsed.ToolCalls[0].ThoughtSignature) != "sig-next" {
		t.Fatalf("unexpected gemini tool call: %+v", parsed.ToolCalls)
	}
	// 验证连续多步解析不会产生重复的合成 CallID（防止跨步或切 Claude/OpenAI 报 400）
	parsed2, err := parseGeminiResponse("gemini-2.5-flash", req.SystemPrompt, fakeResp)
	if err != nil {
		t.Fatal(err)
	}
	if parsed2.ToolCalls[0].ID == parsed.ToolCalls[0].ID {
		t.Fatalf("expected unique synthetic Gemini CallIDs across turns, both got %q", parsed.ToolCalls[0].ID)
	}
	// Output = 200 (candidates) + 150 (thoughts) = 350!
	if parsed.Usage.UncachedInput != 700 || parsed.Usage.CacheRead != 300 || parsed.Usage.Output != 350 || parsed.Usage.Reasoning != 150 {
		t.Fatalf("unexpected gemini usage: %+v", parsed.Usage)
	}
}

func TestFactory_RejectsInvalidSpec(t *testing.T) {
	if _, err := NewFromSpec(context.Background(), "unknown:model", EnvConfig{}); err == nil {
		t.Fatalf("expected error for unknown provider spec")
	}
}

func TestSSECommentFilter_StripsKeepAliveBlocks(t *testing.T) {
	raw := "event: response.created\ndata: {\"type\":\"response.created\"}\n\n: keep-alive\n\n: another comment\n\nevent: response.output_text.delta\ndata: {\"delta\":\"Hi\"}\n\n"
	filtered := newSSECommentFilter(io.NopCloser(strings.NewReader(raw)))
	out, err := io.ReadAll(filtered)
	if err != nil {
		t.Fatalf("read filtered stream: %v", err)
	}
	want := "event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.output_text.delta\ndata: {\"delta\":\"Hi\"}\n\n"
	if string(out) != want {
		t.Fatalf("filtered SSE mismatch:\ngot:  %q\nwant: %q", string(out), want)
	}
}

func TestAllProviders_MultimodalUserAndToolAttachments(t *testing.T) {
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	req := TurnRequest{
		SystemPrompt: "Inspect images.",
		Messages: []Message{
			{
				Role:    RoleUser,
				Content: "Look at this screenshot",
				Attachments: []Attachment{
					{Kind: "image", MIMEType: "image/png", Filename: "screen.png", Data: pngBytes},
				},
			},
			{
				Role:      RoleAssistant,
				ToolCalls: []ToolCall{{ID: "call_img_1", Name: "read_attachment", Arguments: json.RawMessage(`{"path":"a.png"}`)}},
			},
			NewToolResultsMessage([]ToolResult{
				{
					CallID:   "call_img_1",
					ToolName: "read_attachment",
					Content:  `{"filename":"a.png","mime_type":"image/png","bytes":8}`,
					Attachments: []Attachment{
						{Kind: "image", MIMEType: "image/png", Filename: "a.png", Data: pngBytes},
					},
				},
			}),
		},
	}

	// 1. OpenAI Chat: user multipart + tool message + follow-up user image message
	chatParams, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatalf("openai_chat multimodal failed: %v", err)
	}
	chatWire, _ := json.Marshal(chatParams)
	if strings.Count(string(chatWire), "data:image/png;base64,") != 2 {
		t.Fatalf("openai_chat expected 2 image data URIs (user + tool follow-up), got wire: %s", string(chatWire))
	}

	// 2. OpenAI Responses: user input_image + function_call_output + follow-up user input_image
	respParams, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatalf("openai_responses multimodal failed: %v", err)
	}
	respWire, _ := json.Marshal(respParams)
	if strings.Count(string(respWire), "data:image/png;base64,") != 2 {
		t.Fatalf("openai_responses expected 2 image data URIs, got wire: %s", string(respWire))
	}

	// 3. Anthropic: user image block + tool_result embedded image block
	anthParams, err := buildAnthropicParams("claude-sonnet-4-5", req)
	if err != nil {
		t.Fatalf("anthropic multimodal failed: %v", err)
	}
	anthWire, _ := json.Marshal(anthParams)
	if strings.Count(string(anthWire), `"media_type":"image/png"`) != 2 {
		t.Fatalf("anthropic expected 2 base64 image blocks (user + tool_result), got wire: %s", string(anthWire))
	}

	// 4. Gemini: user InlineData part + FunctionResponse.Parts InlineData
	contents, _, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatalf("gemini multimodal failed: %v", err)
	}
	if len(contents) < 3 || len(contents[0].Parts) != 2 || contents[0].Parts[1].InlineData == nil {
		t.Fatalf("gemini user message missing InlineData part: %+v", contents[0])
	}
	fr := contents[2].Parts[0].FunctionResponse
	if fr == nil || len(fr.Parts) != 1 || fr.Parts[0].InlineData == nil {
		t.Fatalf("gemini FunctionResponse missing InlineData part: %+v", fr)
	}
}

func TestAllProviders_StructuredJSONSchema(t *testing.T) {
	req := TurnRequest{
		SystemPrompt: "Return JSON only.",
		Messages:     []Message{NewUserMessage("Classify this tool call.")},
		JSONSchema: &JSONSchemaSpec{
			Name:   "tool_approval_review",
			Strict: true,
			Schema: json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["allow","ask","deny"]},"reason":{"type":"string"}},"required":["decision","reason"],"additionalProperties":false}`),
		},
	}

	// 1. OpenAI Chat Completions
	chatParams, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatalf("openai_chat build failed: %v", err)
	}
	chatWire, _ := json.Marshal(chatParams)
	if !strings.Contains(string(chatWire), `"response_format"`) || !strings.Contains(string(chatWire), `"tool_approval_review"`) {
		t.Fatalf("openai_chat missing response_format json_schema: %s", string(chatWire))
	}

	// 2. OpenAI Responses API
	respParams, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatalf("openai_responses build failed: %v", err)
	}
	respWire, _ := json.Marshal(respParams)
	if !strings.Contains(string(respWire), `"text"`) || !strings.Contains(string(respWire), `"tool_approval_review"`) {
		t.Fatalf("openai_responses missing text.format json_schema: %s", string(respWire))
	}

	// 3. Anthropic Claude Messages
	anthParams, err := buildAnthropicParams("claude-sonnet-4-5", req)
	if err != nil {
		t.Fatalf("anthropic build failed: %v", err)
	}
	anthWire, _ := json.Marshal(anthParams)
	if !strings.Contains(string(anthWire), `"output_config"`) || !strings.Contains(string(anthWire), `"decision"`) {
		t.Fatalf("anthropic missing output_config json_schema: %s", string(anthWire))
	}

	// 4. Google Gemini
	_, gemCfg, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatalf("gemini build failed: %v", err)
	}
	if gemCfg.ResponseMIMEType != "application/json" || gemCfg.ResponseJsonSchema == nil {
		t.Fatalf("gemini missing ResponseMIMEType/ResponseJsonSchema: %+v", gemCfg)
	}
}

func TestDeepSeekFlashThinkingAndToolReplay(t *testing.T) {
	var completion openai.ChatCompletion
	if err := json.Unmarshal([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok","reasoning_content":"opaque-test-value"}}]}`), &completion); err != nil {
		t.Fatal(err)
	}
	resp, err := parseOpenAIChatResponse("deepseek-flash", "", &completion)
	if err != nil {
		t.Fatal(err)
	}
	req := TurnRequest{Messages: []Message{NewAssistantMessage(resp)}, Tools: sampleTools()}
	for _, tc := range []struct {
		model           string
		level           ThinkingLevel
		enabled, effort string
		replay          bool
	}{
		{"deepseek-flash", ThinkingHigh, "enabled", "high", true},
		{"deepseek-flash", ThinkingOff, "disabled", "", false},
		{"deepseek-flash", ThinkingAuto, "", "", true},
		{"other", ThinkingHigh, "", "", false},
	} {
		req.ThinkingLevel = tc.level
		params, err := buildOpenAIChatParams(tc.model, req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Thinking struct {
				Type string `json:"type"`
			} `json:"thinking"`
			Effort   string `json:"reasoning_effort"`
			Messages []struct {
				Reasoning string `json:"reasoning_content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Thinking.Type != tc.enabled || wire.Effort != tc.effort || (wire.Messages[0].Reasoning == "opaque-test-value") != tc.replay {
			t.Fatalf("unexpected request for %+v: %s", tc, raw)
		}
	}
}

func TestFlashResponsesStatelessReplay(t *testing.T) {
	const flash = "deepseek-flash"
	var completion responses.Response
	if err := json.Unmarshal([]byte(`{"id":"resp_fixture","status":"completed","output":[{"type":"reasoning","id":"rs_fixture","summary":[],"content":[{"type":"reasoning_text","text":"fixture-note"}]},{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"}]}`), &completion); err != nil {
		t.Fatal(err)
	}
	resp, err := parseOpenAIResponsesResponse(flash, "", &completion)
	if err != nil {
		t.Fatal(err)
	}
	req := TurnRequest{WebSearch: true, Tools: sampleTools(), Messages: []Message{
		NewUserMessage("test"), NewAssistantMessage(resp),
		{Role: RoleTool, ToolResults: []ToolResult{{CallID: "call_1", Content: "ok"}}},
	}}
	for level, effort := range map[ThinkingLevel]string{ThinkingHigh: "high", ThinkingLow: "low", ThinkingMedium: "high", ThinkingOff: "none"} {
		req.ThinkingLevel = level
		params, err := buildOpenAIResponsesParams(flash, true, req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		if !param.IsOmitted(params.PreviousResponseID) || len(params.Tools) != len(req.Tools) ||
			string(params.Reasoning.Effort) != effort || bytes.Contains(raw, []byte("fixture-note")) != (level != ThinkingOff) ||
			!bytes.Contains(raw, []byte("function_call_output")) {
			t.Fatalf("incorrect Flash request: %s", raw)
		}
	}
	params, err := buildOpenAIResponsesParams("other", true, req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(params)
	if err != nil || bytes.Contains(raw, []byte("fixture-note")) {
		t.Fatal("leaked model-specific metadata")
	}
}

func TestFlashResponsesGatewaySelection(t *testing.T) {
	env := EnvConfig{OpenAIChatModel: "deepseek-flash", OpenAIChatBaseURL: "https://example.invalid/v1", OpenAIChatAPIKey: "fake", OpenAIResponsesModel: "gpt-test"}
	p, err := NewFromSpec(context.Background(), "responses:deepseek-flash", env)
	if err != nil || p.Name() != "openai_responses" || SupportsWebSearch(p) || p.(*OpenAIResponsesProvider).enableChaining.Load() {
		t.Fatal("invalid flash provider", err)
	}
	if _, err := NewFromSpec(context.Background(), "responses", env); err == nil {
		t.Fatal("GPT inherited Flash credentials")
	}
	env.OpenAIResponsesAPIKey = "fake-gpt"
	if p, err := NewFromSpec(context.Background(), "responses", env); err != nil || p.Model() != "gpt-test" || !SupportsWebSearch(p) {
		t.Fatal("default route changed", err)
	}
}

func TestResponsesThinkingMatchesNonStreamingBranch(t *testing.T) {
	for _, level := range []ThinkingLevel{ThinkingLow, ThinkingMedium, ThinkingHigh, ThinkingAuto, ThinkingOff} {
		req := TurnRequest{Messages: []Message{NewUserMessage("test")}, ThinkingLevel: level}
		plain, err := buildOpenAIResponsesParams("other", false, req)
		if err != nil {
			t.Fatal(err)
		}
		req.OnDelta = func(StreamDelta) {}
		stream, err := buildOpenAIResponsesParams("other", false, req)
		if err != nil {
			t.Fatal(err)
		}
		want := string(level)
		if level == ThinkingAuto || level == ThinkingOff {
			want = ""
		}
		if string(plain.Reasoning.Effort) != want || stream.Reasoning.Effort != plain.Reasoning.Effort || plain.Reasoning.Summary != "" || (stream.Reasoning.Summary != "") != (level != ThinkingOff) {
			t.Fatalf("unexpected reasoning settings for %v: %+v %+v", level, plain.Reasoning, stream.Reasoning)
		}
	}
}
