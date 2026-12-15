package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/responses"
	"google.golang.org/genai"
)

// 回归：熔断收尾请求保留工具声明但强制 tool_choice=none，四家协议均需正确落到线上参数。
func TestAllProviders_DisableToolUseKeepsToolsWithChoiceNone(t *testing.T) {
	req := TurnRequest{
		SystemPrompt:   "sys",
		Tools:          sampleTools(),
		Messages:       []Message{NewUserMessage("总结")},
		DisableToolUse: true,
	}

	chat, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	assertWireContains(t, "openai_chat", chat, `"tool_choice":"none"`, `"tools":[`)

	resp, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatal(err)
	}
	assertWireContains(t, "openai_responses", resp, `"tool_choice":"none"`, `"tools":[`)

	anth, err := buildAnthropicParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	assertWireContains(t, "anthropic", anth, `"tool_choice":{"type":"none"}`, `"tools":[`)

	_, gemCfg, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(gemCfg.Tools) == 0 || gemCfg.ToolConfig == nil || gemCfg.ToolConfig.FunctionCallingConfig.Mode != genai.FunctionCallingConfigModeNone {
		t.Fatalf("gemini: expected tools kept with mode NONE, got tools=%d cfg=%+v", len(gemCfg.Tools), gemCfg.ToolConfig)
	}

	// 普通工具步不得携带 tool_choice
	req.DisableToolUse = false
	chat, err = buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(chat); strings.Contains(string(b), "tool_choice") {
		t.Fatalf("normal step must not set tool_choice: %s", b)
	}
}

// 回归：输出被 max_tokens 截断时，半截工具调用必须被丢弃并上报 StopMaxTokens，而不是以残缺参数执行。
func TestParse_TruncatedToolCallsDroppedAndReportMaxTokens(t *testing.T) {
	t.Run("openai_chat", func(t *testing.T) {
		var c openai.ChatCompletion
		mustUnmarshal(t, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"length",
			"message":{"role":"assistant","content":"写入中",
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"a.go\",\"content\":\"pack"}}]}}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`, &c)
		resp, err := parseOpenAIChatResponse("m", "", &c)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopMaxTokens {
			t.Fatalf("got calls=%d stop=%s", len(resp.ToolCalls), resp.StopReason)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		var msg anthropic.Message
		mustUnmarshal(t, `{"id":"m1","type":"message","role":"assistant","model":"m","stop_reason":"max_tokens",
			"content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"t1","name":"write_file","input":{"path":"a.go"}}],
			"usage":{"input_tokens":10,"output_tokens":5}}`, &msg)
		// 真实 SDK 流式 Accumulate 会把截断的半截 input 替换成 "{}"（合法 JSON），因此必须按「末尾调用」丢弃
		resp, err := parseAnthropicResponse("m", "", &msg)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopMaxTokens || resp.Text != "ok" {
			t.Fatalf("got calls=%d stop=%s text=%q", len(resp.ToolCalls), resp.StopReason, resp.Text)
		}
	})

	t.Run("openai_responses", func(t *testing.T) {
		var r responses.Response
		mustUnmarshal(t, `{"id":"r1","object":"response","model":"m","status":"incomplete",
			"incomplete_details":{"reason":"max_output_tokens"},
			"output":[{"type":"function_call","id":"fc1","call_id":"c1","name":"write_file","arguments":"{\"path\":\"a.go\",\"con","status":"incomplete"}],
			"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}`, &r)
		resp, err := parseOpenAIResponsesResponse("m", "", &r)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopMaxTokens {
			t.Fatalf("got calls=%d stop=%s", len(resp.ToolCalls), resp.StopReason)
		}
	})

	t.Run("complete_calls_survive_truncation", func(t *testing.T) {
		calls := []ToolCall{
			{ID: "ok", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`)},
			{ID: "bad", Name: "read_file", Arguments: json.RawMessage(`{"path":`)},
			{ID: "cut", Name: "write_file", Arguments: json.RawMessage(`{}`)}, // 末尾调用即便是合法 JSON 也视为被截断
		}
		kept, stop, decided := dropTruncatedToolCalls(calls, true)
		if !decided || stop != StopToolUse || len(kept) != 1 || kept[0].ID != "ok" {
			t.Fatalf("got kept=%+v stop=%s decided=%v", kept, stop, decided)
		}
	})
}

func assertWireContains(t *testing.T, label string, params any, wants ...string) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wants {
		if !strings.Contains(string(b), w) {
			t.Fatalf("%s: wire JSON missing %s\n%s", label, w, b)
		}
	}
}

func mustUnmarshal(t *testing.T, raw string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
}

// 回归：WebSearch 开关在 Responses / Anthropic 上追加原生搜索工具（排在函数工具之后保护前缀缓存），
// 在 Chat / Gemini 上静默忽略；收尾 DisableToolUse 时 tool_choice=none 仍生效。
func TestWebSearch_NativeToolDeclared(t *testing.T) {
	req := TurnRequest{Tools: sampleTools(), Messages: []Message{NewUserMessage("最新 Go 版本？")}, WebSearch: true}

	resp, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(resp.Tools)
	if !strings.HasSuffix(string(b), `{"type":"web_search"}]`) {
		t.Fatalf("responses: web_search must be appended last, got %s", b)
	}

	anth, err := buildAnthropicParams("claude-sonnet-5-5", req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(anth.Tools)
	if !strings.Contains(string(b), `"type":"web_search_20250305"`) || !strings.Contains(string(b), `"max_uses":5`) {
		t.Fatalf("anthropic: missing web_search_20250305, got %s", b)
	}

	// 无函数工具时也能单独声明搜索
	only, err := buildAnthropicParams("claude-sonnet-5-5", TurnRequest{Messages: req.Messages, WebSearch: true})
	if err != nil || len(only.Tools) != 1 {
		t.Fatalf("anthropic: expected search-only tools, got %d (%v)", len(only.Tools), err)
	}

	chat, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(chat); strings.Contains(string(b), "web_search") {
		t.Fatalf("chat must ignore WebSearch: %s", b)
	}
}

// 回归：原生搜索的服务端块不转成本地 ToolCall，引用来源去重后以 Sources 列表追加到正文。
func TestWebSearch_CitationsParsedNotToolCalls(t *testing.T) {
	t.Run("anthropic", func(t *testing.T) {
		var msg anthropic.Message
		mustUnmarshal(t, `{"id":"m1","type":"message","role":"assistant","model":"m","stop_reason":"end_turn",
			"content":[
				{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"go release"}},
				{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://go.dev/doc/devel/release","title":"Release History","encrypted_content":"x"}]},
				{"type":"text","text":"最新稳定版是 ","citations":null},
				{"type":"text","text":"Go 1.27.5","citations":[{"type":"web_search_result_location","url":"https://go.dev/doc/devel/release","title":"Release History","encrypted_index":"e","cited_text":"go1.27.5"}]},
				{"type":"text","text":"。","citations":[{"type":"web_search_result_location","url":"https://go.dev/doc/devel/release","title":"Release History","encrypted_index":"e","cited_text":"dup"}]}
			],
			"usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":1}}}`, &msg)
		resp, err := parseAnthropicResponse("m", "", &msg)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopEndTurn {
			t.Fatalf("server tool blocks must not become ToolCalls: %+v stop=%s", resp.ToolCalls, resp.StopReason)
		}
		want := "最新稳定版是 Go 1.27.5。\n\nSources:\n- [Release History](https://go.dev/doc/devel/release)"
		if resp.Text != want || len(resp.Citations) != 1 {
			t.Fatalf("got text=%q cites=%+v", resp.Text, resp.Citations)
		}
	})

	t.Run("anthropic_pause_turn", func(t *testing.T) {
		var msg anthropic.Message
		mustUnmarshal(t, `{"id":"m2","type":"message","role":"assistant","model":"m","stop_reason":"pause_turn",
			"content":[{"type":"server_tool_use","id":"srvtoolu_2","name":"web_search","input":{"query":"q"}}],
			"usage":{"input_tokens":1,"output_tokens":1}}`, &msg)
		resp, err := parseAnthropicResponse("m", "", &msg)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StopReason != StopMaxTokens || len(resp.ToolCalls) != 0 {
			t.Fatalf("pause_turn must map to StopMaxTokens for auto-continue, got %s", resp.StopReason)
		}
	})

	t.Run("openai_responses", func(t *testing.T) {
		var r responses.Response
		mustUnmarshal(t, `{"id":"r1","object":"response","model":"m","status":"completed",
			"output":[
				{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"go release"}},
				{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Go 1.27.5 is latest.",
					"annotations":[{"type":"url_citation","url":"https://go.dev/doc/devel/release","title":"Release History","start_index":0,"end_index":9}]}]}
			],
			"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}`, &r)
		resp, err := parseOpenAIResponsesResponse("m", "", &r)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopEndTurn {
			t.Fatalf("web_search_call must not become ToolCall: %+v", resp.ToolCalls)
		}
		if !strings.HasSuffix(resp.Text, "Sources:\n- [Release History](https://go.dev/doc/devel/release)") {
			t.Fatalf("missing sources: %q", resp.Text)
		}
	})
}

// 回归：ThinkingLevel 应在 Anthropic / Gemini 两个支持思考档位的协议上落到原生 wire 参数；
// off 档位 Anthropic 显式禁用、Gemini 用 -1 关闭；auto（零值）保持不设置。
func TestThinkingLevel_MapsToNativeParams(t *testing.T) {
	base := TurnRequest{
		SystemPrompt: "sys",
		Messages:     []Message{NewUserMessage("hi")},
	}

	t.Run("anthropic_enabled_budget", func(t *testing.T) {
		req := base
		req.ThinkingLevel = ThinkingMedium
		p, err := buildAnthropicParams("claude-sonnet-4-5", req)
		if err != nil {
			t.Fatal(err)
		}
		if p.Thinking.OfEnabled == nil {
			t.Fatal("ThinkingLevel=medium must enable ThinkingConfig on anthropic")
		}
		if p.Thinking.OfEnabled.BudgetTokens != 8192 {
			t.Fatalf("budget = %d, want 8192", p.Thinking.OfEnabled.BudgetTokens)
		}
		if p.MaxTokens <= p.Thinking.OfEnabled.BudgetTokens {
			t.Fatalf("MaxTokens %d must exceed BudgetTokens %d", p.MaxTokens, p.Thinking.OfEnabled.BudgetTokens)
		}
	})

	t.Run("anthropic_off_disabled", func(t *testing.T) {
		req := base
		req.ThinkingLevel = ThinkingOff
		p, err := buildAnthropicParams("claude-sonnet-4-5", req)
		if err != nil {
			t.Fatal(err)
		}
		if p.Thinking.OfDisabled == nil {
			t.Fatal("ThinkingLevel=off must set ThinkingConfigDisabled on anthropic")
		}
	})

	t.Run("anthropic_auto_omitted", func(t *testing.T) {
		req := base
		req.ThinkingLevel = ThinkingAuto
		p, err := buildAnthropicParams("claude-sonnet-4-5", req)
		if err != nil {
			t.Fatal(err)
		}
		if p.Thinking.OfEnabled != nil || p.Thinking.OfDisabled != nil {
			t.Fatal("ThinkingLevel=auto must leave Thinking unset on anthropic")
		}
	})

	t.Run("gemini_budget_levels", func(t *testing.T) {
		cases := []struct {
			level  ThinkingLevel
			budget int32
		}{
			{ThinkingOff, -1},
			{ThinkingLow, 512},
			{ThinkingMedium, 8192},
			{ThinkingHigh, 24576},
		}
		for _, c := range cases {
			req := base
			req.ThinkingLevel = c.level
			_, cfg, err := buildGeminiRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ThinkingConfig == nil || cfg.ThinkingConfig.ThinkingBudget == nil ||
				*cfg.ThinkingConfig.ThinkingBudget != c.budget {
				t.Fatalf("level=%s: want budget %d, got %+v", c.level, c.budget, cfg.ThinkingConfig)
			}
		}
	})

	t.Run("gemini_auto_omitted", func(t *testing.T) {
		req := base
		req.ThinkingLevel = ThinkingAuto
		_, cfg, err := buildGeminiRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ThinkingConfig != nil {
			t.Fatal("ThinkingLevel=auto must leave ThinkingConfig nil on gemini")
		}
	})
}
