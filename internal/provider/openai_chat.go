package provider

import (
	"context"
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
	opts := []option.RequestOption{option.WithAPIKey(cfg.APIKey)}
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
func (p *OpenAIChatProvider) Complete(ctx context.Context, req TurnRequest) (TurnResponse, error) {
	params, err := buildOpenAIChatParams(p.model, req)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("openai_chat build params: %w", err)
	}
	completion, err := p.client.Chat.Completions.New(ctx, params)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("openai_chat request failed: %w", err)
	}
	return parseOpenAIChatResponse(p.model, req.SystemPrompt, completion)
}

func buildOpenAIChatParams(model string, req TurnRequest) (openai.ChatCompletionNewParams, error) {
	msgs := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.SystemPrompt) != "" {
		msgs = append(msgs, openai.SystemMessage(req.SystemPrompt))
	}

	for _, m := range req.Messages {
		switch m.Role {
		case RoleUser:
			msgs = append(msgs, openai.UserMessage(m.Content))
		case RoleAssistant:
			asst := &openai.ChatCompletionAssistantMessageParam{}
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
			// Chat Completions 协议要求将单步并行结果展开为 N 条独立的 role="tool" 消息
			for _, tr := range m.ToolResults {
				msgs = append(msgs, openai.ToolMessage(tr.Content, tr.CallID))
			}
		}
	}

	params := openai.ChatCompletionNewParams{
		Model:    openai.ChatModel(model),
		Messages: msgs,
	}
	if req.MaxTokens > 0 {
		params.MaxCompletionTokens = param.NewOpt(int64(req.MaxTokens))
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

	stopReason := mapChatFinishReason(choice.FinishReason, len(calls) > 0)

	return TurnResponse{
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
