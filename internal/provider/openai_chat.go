package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/shared"
)

// OpenAIChatConfig 配置 OpenAI 兼容 Chat Completions 适配器（支持 DeepSeek / OpenAI / Ollama / 中转网关）。
type OpenAIChatConfig struct {
	APIKey  string
	BaseURL string
	Model   string
}

// OpenAIChatProvider 实现基于官方 openai-go SDK 的 Chat Completions 协议适配器。
type OpenAIChatProvider struct {
	client openai.Client
	model  string
}

// NewOpenAIChatProvider 创建 Chat Completions 适配器实例。
func NewOpenAIChatProvider(cfg OpenAIChatConfig) (*OpenAIChatProvider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("openai_chat: api key is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("openai_chat: model is required")
	}
	opts := []option.RequestOption{
		option.WithAPIKey(cfg.APIKey),
		option.WithMiddleware(sseKeepAliveSanitizer()),
	}
	if base := strings.TrimSpace(cfg.BaseURL); base != "" {
		opts = append(opts, option.WithBaseURL(base))
	}
	return &OpenAIChatProvider{
		client: openai.NewClient(opts...),
		model:  cfg.Model,
	}, nil
}

func (p *OpenAIChatProvider) Name() string  { return "openai_chat" }
func (p *OpenAIChatProvider) Model() string { return p.model }

// Complete 将规范 TurnRequest 翻译为 Chat Completions 请求并归一化响应。
// 当 req.OnDelta 非空时自动切换为官方 SDK 原生 SSE 流式传输，实时推送 reasoning_content（思考）与正文增量。
func (p *OpenAIChatProvider) Complete(ctx context.Context, req TurnRequest) (TurnResponse, error) {
	params, err := buildOpenAIChatParams(p.model, req)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("openai_chat build params: %w", err)
	}
	if req.OnDelta != nil {
		return p.completeStreaming(ctx, params, req)
	}
	completion, err := p.client.Chat.Completions.New(ctx, params)
	// 兼容不支持 json_schema 或 response_format 的第三方中转网关（如部分 DeepSeek 网关仅支持 json_object）
	if err != nil && req.JSONSchema != nil && params.ResponseFormat.OfJSONSchema != nil {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONObject: &shared.ResponseFormatJSONObjectParam{},
		}
		completion, err = p.client.Chat.Completions.New(ctx, params)
	}
	if err != nil && req.JSONSchema != nil && params.ResponseFormat.OfJSONObject != nil {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{}
		completion, err = p.client.Chat.Completions.New(ctx, params)
	}
	if err != nil {
		return TurnResponse{}, fmt.Errorf("openai_chat request failed: %w", err)
	}
	return parseOpenAIChatResponse(p.model, req.SystemPrompt, completion)
}

func (p *OpenAIChatProvider) completeStreaming(ctx context.Context, params openai.ChatCompletionNewParams, req TurnRequest) (TurnResponse, error) {
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: param.NewOpt(true),
	}
	stream := p.client.Chat.Completions.NewStreaming(ctx, params)
	defer stream.Close()

	var acc openai.ChatCompletionAccumulator
	var thinkingBuf strings.Builder

	for stream.Next() {
		chunk := stream.Current()
		acc.AddChunk(chunk)
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		// openai-go marks unknown extensions invalid even for strings. Decode Raw directly.
		if f, ok := delta.JSON.ExtraFields["reasoning_content"]; ok {
			var rText string
			if err := json.Unmarshal([]byte(f.Raw()), &rText); err == nil && rText != "" {
				thinkingBuf.WriteString(rText)
				req.OnDelta(StreamDelta{Kind: DeltaThinking, Text: rText})
			}
		}
		if delta.Content != "" {
			req.OnDelta(StreamDelta{Kind: DeltaText, Text: delta.Content})
		}
	}
	if err := stream.Err(); err != nil {
		return TurnResponse{}, fmt.Errorf("openai_chat stream failed: %w", err)
	}
	resp, err := parseOpenAIChatResponse(p.model, req.SystemPrompt, &acc.ChatCompletion)
	if err != nil {
		return TurnResponse{}, err
	}
	resp.Thinking = thinkingBuf.String()
	if p.model == "deepseek-flash" {
		resp.ProviderMeta.ReasoningContent = resp.Thinking
	}
	return resp, nil
}

func buildOpenAIChatParams(model string, req TurnRequest) (openai.ChatCompletionNewParams, error) {
	msgs := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.SystemPrompt) != "" {
		msgs = append(msgs, openai.SystemMessage(req.SystemPrompt))
	}

	for _, m := range req.Messages {
		switch m.Role {
		case RoleUser:
			if len(m.Images) == 0 && len(m.Attachments) == 0 {
				msgs = append(msgs, openai.UserMessage(m.Content))
				break
			}
			parts := make([]openai.ChatCompletionContentPartUnionParam, 0, 1+len(m.Images)+len(m.Attachments))
			if m.Content != "" {
				parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfText: &openai.ChatCompletionContentPartTextParam{Text: m.Content}})
			}
			for _, a := range mediaAttachments(m.Images, m.Attachments) {
				if len(a.Data) == 0 {
					continue
				}
				enc := base64.StdEncoding.EncodeToString(a.Data)
				if strings.HasPrefix(a.MIMEType, "image/") {
					parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfImageURL: &openai.ChatCompletionContentPartImageParam{ImageURL: openai.ChatCompletionContentPartImageImageURLParam{URL: "data:" + a.MIMEType + ";base64," + enc}}})
				} else if strings.HasPrefix(a.MIMEType, "audio/") {
					format := "mp3"
					if strings.Contains(a.MIMEType, "wav") {
						format = "wav"
					}
					parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfInputAudio: &openai.ChatCompletionContentPartInputAudioParam{InputAudio: openai.ChatCompletionContentPartInputAudioInputAudioParam{Data: enc, Format: format}}})
				} else {
					parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfFile: &openai.ChatCompletionContentPartFileParam{File: openai.ChatCompletionContentPartFileFileParam{FileData: param.NewOpt(enc), Filename: param.NewOpt(a.Filename)}}})
				}
			}
			msgs = append(msgs, openai.ChatCompletionMessageParamUnion{OfUser: &openai.ChatCompletionUserMessageParam{Content: openai.ChatCompletionUserMessageParamContentUnion{OfArrayOfContentParts: parts}}})
		case RoleAssistant:
			asst := &openai.ChatCompletionAssistantMessageParam{}
			// DeepSeek requires reasoning_content on assistant history when tools are enabled.
			// Never send reasoning from a different model or protocol.
			if model == "deepseek-flash" && len(req.Tools) > 0 && req.ThinkingLevel != ThinkingOff {
				var content string
				if meta := m.ProviderMeta; meta != nil && meta.Provider == "openai_chat" && meta.Model == model {
					content = meta.ReasoningContent
				}
				asst.SetExtraFields(map[string]any{"reasoning_content": content})
			}
			if m.Content != "" {
				asst.Content.OfString = param.NewOpt(m.Content)
			}
			for _, tc := range m.ToolCalls {
				argsStr := string(tc.Arguments)
				if strings.TrimSpace(argsStr) == "" {
					argsStr = "{}"
				}
				asst.ToolCalls = append(asst.ToolCalls, openai.ChatCompletionMessageToolCallParam{
					ID: tc.ID,
					Function: openai.ChatCompletionMessageToolCallFunctionParam{
						Name:      tc.Name,
						Arguments: argsStr,
					},
				})
			}
			msgs = append(msgs, openai.ChatCompletionMessageParamUnion{OfAssistant: asst})
		case RoleTool:
			var attachments []Attachment
			for _, tr := range m.ToolResults {
				msgs = append(msgs, openai.ToolMessage(tr.Content, tr.CallID))
				attachments = append(attachments, mediaAttachments(tr.Images, tr.Attachments)...)
			}
			if len(attachments) > 0 {
				parts := make([]openai.ChatCompletionContentPartUnionParam, 0, len(attachments))
				for _, a := range attachments {
					if len(a.Data) == 0 {
						continue
					}
					enc := base64.StdEncoding.EncodeToString(a.Data)
					if strings.HasPrefix(a.MIMEType, "image/") {
						parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfImageURL: &openai.ChatCompletionContentPartImageParam{ImageURL: openai.ChatCompletionContentPartImageImageURLParam{URL: "data:" + a.MIMEType + ";base64," + enc}}})
					}
				}
				if len(parts) > 0 {
					msgs = append(msgs, openai.UserMessage(parts))
				}
			}
		}
	}

	params := openai.ChatCompletionNewParams{
		Model:    openai.ChatModel(model),
		Messages: msgs,
	}
	if model == "deepseek-flash" {
		switch req.ThinkingLevel {
		case ThinkingOff:
			params.SetExtraFields(map[string]any{"thinking": map[string]string{"type": "disabled"}})
		case ThinkingLow, ThinkingMedium, ThinkingHigh:
			params.SetExtraFields(map[string]any{"thinking": map[string]string{"type": "enabled"}})
			params.ReasoningEffort = shared.ReasoningEffort(req.ThinkingLevel)
		}
	}
	if req.MaxTokens > 0 {
		params.MaxCompletionTokens = param.NewOpt(int64(req.MaxTokens))
	}
	if req.Temperature != nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}

	if len(req.Tools) > 0 {
		tools := make([]openai.ChatCompletionToolParam, 0, len(req.Tools))
		for _, spec := range req.Tools {
			schemaMap, err := decodeSchemaObject(spec.InputSchema)
			if err != nil {
				return params, fmt.Errorf("tool %q schema: %w", spec.Name, err)
			}
			fn := shared.FunctionDefinitionParam{
				Name:       spec.Name,
				Parameters: shared.FunctionParameters(schemaMap),
			}
			if spec.Description != "" {
				fn.Description = param.NewOpt(spec.Description)
			}
			tools = append(tools, openai.ChatCompletionToolParam{Function: fn})
		}
		params.Tools = tools
		if req.DisableToolUse {
			params.ToolChoice = openai.ChatCompletionToolChoiceOptionUnionParam{
				OfAuto: param.NewOpt(string(openai.ChatCompletionToolChoiceOptionAutoNone)),
			}
		}
	}

	if req.JSONSchema != nil {
		if len(req.JSONSchema.Schema) > 0 {
			schemaMap, err := decodeSchemaObject(req.JSONSchema.Schema)
			if err != nil {
				return params, fmt.Errorf("json_schema: %w", err)
			}
			name := strings.TrimSpace(req.JSONSchema.Name)
			if name == "" {
				name = "response"
			}
			params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
				OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
					JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
						Name:   name,
						Schema: schemaMap,
						Strict: param.NewOpt(req.JSONSchema.Strict),
					},
				},
			}
		} else {
			params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
				OfJSONObject: &shared.ResponseFormatJSONObjectParam{},
			}
		}
	}

	return params, nil
}

func parseOpenAIChatResponse(model, systemPrompt string, c *openai.ChatCompletion) (TurnResponse, error) {
	if c == nil || len(c.Choices) == 0 {
		return TurnResponse{}, fmt.Errorf("openai_chat: empty choices in response")
	}
	choice := c.Choices[0]

	var calls []ToolCall
	for _, tc := range choice.Message.ToolCalls {
		args := strings.TrimSpace(tc.Function.Arguments)
		if args == "" {
			args = "{}"
		}
		calls = append(calls, ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: json.RawMessage(args),
		})
	}

	// OpenAI Chat 账单规则：PromptTokens 已含 CachedTokens，CompletionTokens 已含 ReasoningTokens
	cached := int(c.Usage.PromptTokensDetails.CachedTokens)
	uncached := max(0, int(c.Usage.PromptTokens)-cached)
	reasoning := int(c.Usage.CompletionTokensDetails.ReasoningTokens)

	calls, stopReason, decided := dropTruncatedToolCalls(calls, choice.FinishReason == "length")
	if !decided {
		stopReason = mapChatFinishReason(choice.FinishReason, false)
	}

	var reasoningContent string
	if model == "deepseek-flash" {
		if f, ok := choice.Message.JSON.ExtraFields["reasoning_content"]; ok {
			_ = json.Unmarshal([]byte(f.Raw()), &reasoningContent)
		}
	}
	return TurnResponse{
		Thinking:  reasoningContent,
		Text:      choice.Message.Content,
		ToolCalls: calls,
		Usage: NormalizedUsage{
			UncachedInput: uncached,
			CacheRead:     cached,
			Output:        int(c.Usage.CompletionTokens),
			Reasoning:     reasoning,
		},
		StopReason: stopReason,
		ProviderMeta: &ProviderMeta{
			Provider:         "openai_chat",
			ReasoningContent: reasoningContent,
			Model:            model,
			SystemPromptHash: HashSystemPrompt(systemPrompt),
		},
	}, nil
}

func mapChatFinishReason(reason string, hasToolCalls bool) StopReason {
	if hasToolCalls || reason == "tool_calls" {
		return StopToolUse
	}
	switch reason {
	case "stop":
		return StopEndTurn
	case "length":
		return StopMaxTokens
	default:
		return StopOther
	}
}

func decodeSchemaObject(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}
