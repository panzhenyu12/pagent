package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"google.golang.org/genai"
)

// geminiCallSeq 跨单次调用与跨步单调递增，避免多步工具调用产生重复的合成 CallID（切换 Claude/OpenAI 时防 400）。
var geminiCallSeq atomic.Int64

func nextGeminiCallID() string {
	seq := geminiCallSeq.Add(1)
	var rnd [2]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("gemini_call_%d_%s", seq, hex.EncodeToString(rnd[:]))
}

// GeminiConfig 配置 Google Gemini generateContent 适配器。
type GeminiConfig struct {
	APIKey  string
	BaseURL string
	Model   string
}

// GeminiProvider 实现基于官方 google.golang.org/genai SDK 的适配器。
// 重点处理的协议差异：
//  1. SystemPrompt 映射到 GenerateContentConfig.SystemInstruction；
//  2. RoleTool 映射为 user 角色的 FunctionResponse parts（强依赖 ToolName）；
//  3. 仅对源自 gemini 的历史工具调用原样透传 ThoughtSignature，跨模型切换时自动省略；
//  4. 账单归一化：CandidatesTokenCount 不含 ThoughtsTokenCount，必须相加计入 Output。
type GeminiProvider struct {
	client *genai.Client
	model  string
}

// NewGeminiProvider 创建 Gemini 适配器实例。
func NewGeminiProvider(ctx context.Context, cfg GeminiConfig) (*GeminiProvider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("gemini: api key is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("gemini: model is required")
	}
	cc := &genai.ClientConfig{
		APIKey:  cfg.APIKey,
		Backend: genai.BackendGeminiAPI,
	}
	if base := strings.TrimSpace(cfg.BaseURL); base != "" {
		cc.HTTPOptions = genai.HTTPOptions{BaseURL: base}
	}
	client, err := genai.NewClient(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("gemini init client: %w", err)
	}
	return &GeminiProvider{
		client: client,
		model:  cfg.Model,
	}, nil
}

func (p *GeminiProvider) Name() string  { return "gemini" }
func (p *GeminiProvider) Model() string { return p.model }

// Complete 将规范 TurnRequest 翻译为 Gemini Contents + GenerateContentConfig 并归一化响应。
// 当 req.OnDelta 非空时自动使用 GenerateContentStream，实时区分 Thought 思考块与可见正文。
func (p *GeminiProvider) Complete(ctx context.Context, req TurnRequest) (TurnResponse, error) {
	contents, cfg, err := buildGeminiRequest(req)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("gemini build request: %w", err)
	}
	if req.OnDelta != nil {
		return p.completeStreaming(ctx, contents, cfg, req)
	}
	resp, err := p.client.Models.GenerateContent(ctx, p.model, contents, cfg)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("gemini request failed: %w", err)
	}
	return parseGeminiResponse(p.model, req.SystemPrompt, resp)
}

func (p *GeminiProvider) completeStreaming(ctx context.Context, contents []*genai.Content, cfg *genai.GenerateContentConfig, req TurnRequest) (TurnResponse, error) {
	var textBuf, thinkingBuf strings.Builder
	var calls []ToolCall
	var lastUsage *genai.GenerateContentResponseUsageMetadata
	var finishReason genai.FinishReason

	for chunk, err := range p.client.Models.GenerateContentStream(ctx, p.model, contents, cfg) {
		if err != nil {
			return TurnResponse{}, fmt.Errorf("gemini stream failed: %w", err)
		}
		if chunk == nil {
			continue
		}
		if chunk.UsageMetadata != nil {
			lastUsage = chunk.UsageMetadata
		}
		if len(chunk.Candidates) == 0 {
			continue
		}
		cand := chunk.Candidates[0]
		if cand.FinishReason != "" {
			finishReason = cand.FinishReason
		}
		if cand.Content == nil {
			continue
		}
		for _, part := range cand.Content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				fc := part.FunctionCall
				id := fc.ID
				if id == "" {
					id = nextGeminiCallID()
				}
				argsBytes, err := json.Marshal(fc.Args)
				if err != nil || len(argsBytes) == 0 || string(argsBytes) == "null" {
					argsBytes = []byte(`{}`)
				}
				var sig []byte
				if len(part.ThoughtSignature) > 0 {
					sig = make([]byte, len(part.ThoughtSignature))
					copy(sig, part.ThoughtSignature)
				}
				calls = append(calls, ToolCall{
					ID:               id,
					Name:             fc.Name,
					Arguments:        json.RawMessage(argsBytes),
					ThoughtSignature: sig,
				})
				continue
			}
			if part.Thought && part.Text != "" {
				thinkingBuf.WriteString(part.Text)
				req.OnDelta(StreamDelta{Kind: DeltaThinking, Text: part.Text})
			} else if !part.Thought && part.Text != "" {
				textBuf.WriteString(part.Text)
				req.OnDelta(StreamDelta{Kind: DeltaText, Text: part.Text})
			}
		}
	}

	var usage NormalizedUsage
	if lastUsage != nil {
		totalIn := int(lastUsage.PromptTokenCount) + int(lastUsage.ToolUsePromptTokenCount)
		cached := int(lastUsage.CachedContentTokenCount)
		thoughts := int(lastUsage.ThoughtsTokenCount)
		usage = NormalizedUsage{
			UncachedInput: max(0, totalIn-cached),
			CacheRead:     cached,
			Output:        int(lastUsage.CandidatesTokenCount) + thoughts,
			Reasoning:     thoughts,
		}
	}

	stopReason := StopEndTurn
	if len(calls) > 0 {
		stopReason = StopToolUse
	} else if finishReason == genai.FinishReasonMaxTokens {
		stopReason = StopMaxTokens
	} else if finishReason != "" && finishReason != genai.FinishReasonStop {
		stopReason = StopOther
	}

	return TurnResponse{
		Text:       textBuf.String(),
		Thinking:   thinkingBuf.String(),
		ToolCalls:  calls,
		Usage:      usage,
		StopReason: stopReason,
		ProviderMeta: &ProviderMeta{
			Provider:         "gemini",
			Model:            p.model,
			SystemPromptHash: HashSystemPrompt(req.SystemPrompt),
		},
	}, nil
}

func buildGeminiRequest(req TurnRequest) ([]*genai.Content, *genai.GenerateContentConfig, error) {
	var contents []*genai.Content
	appendContent := func(role string, parts []*genai.Part) {
		if len(parts) == 0 {
			return
		}
		if len(contents) > 0 && contents[len(contents)-1].Role == role {
			contents[len(contents)-1].Parts = append(contents[len(contents)-1].Parts, parts...)
			return
		}
		contents = append(contents, &genai.Content{
			Role:  role,
			Parts: parts,
		})
	}

	for _, m := range req.Messages {
		switch m.Role {
		case RoleUser:
			var parts []*genai.Part
			if m.Content != "" {
				parts = append(parts, genai.NewPartFromText(m.Content))
			}
			for _, a := range mediaAttachments(m.Images, m.Attachments) {
				if len(a.Data) > 0 && a.MIMEType != "" {
					parts = append(parts, genai.NewPartFromBytes(a.Data, a.MIMEType))
				}
			}
			appendContent(genai.RoleUser, parts)
		case RoleAssistant:
			var parts []*genai.Part
			if m.Content != "" {
				parts = append(parts, genai.NewPartFromText(m.Content))
			}
			isSameProvider := m.ProviderMeta != nil && m.ProviderMeta.Provider == "gemini"
			for _, tc := range m.ToolCalls {
				argsMap := map[string]any{}
				if len(tc.Arguments) > 0 && json.Valid(tc.Arguments) {
					_ = json.Unmarshal(tc.Arguments, &argsMap)
				}
				part := &genai.Part{
					FunctionCall: &genai.FunctionCall{
						ID:   tc.ID,
						Name: tc.Name,
						Args: argsMap,
					},
				}
				// 仅同厂商历史才透传 thoughtSignature；跨模型切换来的工具调用直接省略
				if isSameProvider && len(tc.ThoughtSignature) > 0 {
					sig := make([]byte, len(tc.ThoughtSignature))
					copy(sig, tc.ThoughtSignature)
					part.ThoughtSignature = sig
				}
				parts = append(parts, part)
			}
			appendContent(genai.RoleModel, parts)
		case RoleTool:
			parts := make([]*genai.Part, 0, len(m.ToolResults))
			for _, tr := range m.ToolResults {
				payload := map[string]any{"output": tr.Content}
				if tr.IsError {
					payload = map[string]any{"error": tr.Content}
				}
				fr := &genai.FunctionResponse{ID: tr.CallID, Name: tr.ToolName, Response: payload}
				for _, a := range mediaAttachments(tr.Images, tr.Attachments) {
					if len(a.Data) > 0 {
						fr.Parts = append(fr.Parts, &genai.FunctionResponsePart{InlineData: &genai.FunctionResponseBlob{Data: a.Data, MIMEType: a.MIMEType, DisplayName: a.Filename}})
					}
				}
				parts = append(parts, &genai.Part{FunctionResponse: fr})
			}
			appendContent(genai.RoleUser, parts)
		}
	}

	cfg := &genai.GenerateContentConfig{}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		cfg.SystemInstruction = &genai.Content{
			Parts: []*genai.Part{genai.NewPartFromText(req.SystemPrompt)},
		}
	}
	if req.MaxTokens > 0 {
		cfg.MaxOutputTokens = int32(req.MaxTokens)
	}
	if req.Temperature != nil {
		cfg.Temperature = genai.Ptr(float32(*req.Temperature))
	}
	if len(req.Tools) > 0 {
		decls := make([]*genai.FunctionDeclaration, 0, len(req.Tools))
		for _, spec := range req.Tools {
			schemaMap, err := decodeSchemaObject(spec.InputSchema)
			if err != nil {
				return nil, nil, fmt.Errorf("tool %q schema: %w", spec.Name, err)
			}
			decls = append(decls, &genai.FunctionDeclaration{
				Name:                 spec.Name,
				Description:          spec.Description,
				ParametersJsonSchema: schemaMap,
			})
		}
		cfg.Tools = []*genai.Tool{{FunctionDeclarations: decls}}
		if req.DisableToolUse {
			cfg.ToolConfig = &genai.ToolConfig{
				FunctionCallingConfig: &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeNone},
			}
		}
	}

	if req.JSONSchema != nil {
		cfg.ResponseMIMEType = "application/json"
		if len(req.JSONSchema.Schema) > 0 {
			schemaMap, err := decodeSchemaObject(req.JSONSchema.Schema)
			if err != nil {
				return nil, nil, fmt.Errorf("json_schema: %w", err)
			}
			cfg.ResponseJsonSchema = schemaMap
		}
	}

	// 扩展思考档位映射：-1 = 关闭；0 = 模型自决（auto）；>0 = 指定 budget token 数。
	switch req.ThinkingLevel {
	case ThinkingOff:
		budget := int32(-1)
		cfg.ThinkingConfig = &genai.ThinkingConfig{ThinkingBudget: &budget}
	case ThinkingLow:
		budget := int32(512)
		cfg.ThinkingConfig = &genai.ThinkingConfig{ThinkingBudget: &budget}
	case ThinkingMedium:
		budget := int32(8192)
		cfg.ThinkingConfig = &genai.ThinkingConfig{ThinkingBudget: &budget}
	case ThinkingHigh:
		budget := int32(24576)
		cfg.ThinkingConfig = &genai.ThinkingConfig{ThinkingBudget: &budget}
	}

	return contents, cfg, nil
}

func parseGeminiResponse(model, systemPrompt string, resp *genai.GenerateContentResponse) (TurnResponse, error) {
	if resp == nil || len(resp.Candidates) == 0 {
		return TurnResponse{}, fmt.Errorf("gemini: empty candidates in response")
	}
	cand := resp.Candidates[0]

	var textParts []string
	var calls []ToolCall

	if cand.Content != nil {
		for _, part := range cand.Content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				fc := part.FunctionCall
				id := fc.ID
				if id == "" {
					// Gemini 某些模型/版本不返回 FunctionCall.ID，使用全局单调+随机后缀避免跨步冲突
					id = nextGeminiCallID()
				}
				argsBytes, err := json.Marshal(fc.Args)
				if err != nil || len(argsBytes) == 0 || string(argsBytes) == "null" {
					argsBytes = []byte(`{}`)
				}
				var sig []byte
				if len(part.ThoughtSignature) > 0 {
					sig = make([]byte, len(part.ThoughtSignature))
					copy(sig, part.ThoughtSignature)
				}
				calls = append(calls, ToolCall{
					ID:               id,
					Name:             fc.Name,
					Arguments:        json.RawMessage(argsBytes),
					ThoughtSignature: sig,
				})
				continue
			}
			// 跳过内部思考文本（part.Thought == true），只收集可见回复
			if !part.Thought && part.Text != "" {
				textParts = append(textParts, part.Text)
			}
		}
	}

	var usage NormalizedUsage
	if u := resp.UsageMetadata; u != nil {
		// Gemini 账单规则：PromptTokenCount 已含缓存；CandidatesTokenCount 不含 ThoughtsTokenCount，必须相加
		totalIn := int(u.PromptTokenCount) + int(u.ToolUsePromptTokenCount)
		cached := int(u.CachedContentTokenCount)
		thoughts := int(u.ThoughtsTokenCount)
		usage = NormalizedUsage{
			UncachedInput: max(0, totalIn-cached),
			CacheRead:     cached,
			Output:        int(u.CandidatesTokenCount) + thoughts,
			Reasoning:     thoughts,
		}
	}

	stopReason := StopEndTurn
	if len(calls) > 0 {
		stopReason = StopToolUse
	} else if cand.FinishReason == genai.FinishReasonMaxTokens {
		stopReason = StopMaxTokens
	} else if cand.FinishReason != "" && cand.FinishReason != genai.FinishReasonStop {
		stopReason = StopOther
	}

	return TurnResponse{
		Text:       strings.Join(textParts, "\n"),
		ToolCalls:  calls,
		Usage:      usage,
		StopReason: stopReason,
		ProviderMeta: &ProviderMeta{
			Provider:         "gemini",
			Model:            model,
			SystemPromptHash: HashSystemPrompt(systemPrompt),
		},
	}, nil
}
