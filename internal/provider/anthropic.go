package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

const defaultAnthropicMaxTokens = 8192

// AnthropicConfig 配置 Claude Messages API 适配器。
type AnthropicConfig struct {
	APIKey       string
	BaseURL      string
	Model        string
	UseAuthToken bool // 兼容部分中转网关使用 Authorization: Bearer 而非仅 x-api-key
}

// AnthropicProvider 实现基于官方 anthropic-sdk-go 的 Messages 协议适配器。
// 重点处理的协议差异：
//  1. SystemPrompt 必须放在顶层 params.System；
//  2. RoleTool 映射为 user 角色的 tool_result blocks，且自动合并相邻同角色消息满足严格交替；
//  3. 跨模型切换时自动将非法 tool_use.id 确定性清洗为 ^[a-zA-Z0-9_-]+$；
//  4. 账单归一化：InputTokens 不含缓存读写，三者必须独立记账。
type AnthropicProvider struct {
	client anthropic.Client
	model  string
}

// NewAnthropicProvider 创建 Anthropic Messages 适配器实例。
func NewAnthropicProvider(cfg AnthropicConfig) (*AnthropicProvider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("anthropic: api key is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("anthropic: model is required")
	}
	var opts []option.RequestOption
	if cfg.UseAuthToken {
		opts = append(opts, option.WithAuthToken(cfg.APIKey))
	} else {
		opts = append(opts, option.WithAPIKey(cfg.APIKey))
	}
	if base := strings.TrimSpace(cfg.BaseURL); base != "" {
		opts = append(opts, option.WithBaseURL(base))
	}
	return &AnthropicProvider{
		client: anthropic.NewClient(opts...),
		model:  cfg.Model,
	}, nil
}

func (p *AnthropicProvider) Name() string  { return "anthropic" }
func (p *AnthropicProvider) Model() string { return p.model }

// SupportsWebSearch 表示 Anthropic Messages 协议支持服务端 web_search_20250305。
func (p *AnthropicProvider) SupportsWebSearch() bool { return true }

// anthropicWebSearchMaxUses 限制单次请求内服务端搜索次数，控制费用与延迟。
const anthropicWebSearchMaxUses = 5

// Complete 将规范 TurnRequest 翻译为 Claude Messages 请求并归一化响应。
// 当 req.OnDelta 非空时自动切换为官方 SDK 原生 SSE 流式接口，实时回调 thinking_delta 与 text_delta。
func (p *AnthropicProvider) Complete(ctx context.Context, req TurnRequest) (TurnResponse, error) {
	params, err := buildAnthropicParams(p.model, req)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("anthropic build params: %w", err)
	}
	if req.OnDelta != nil {
		return p.completeStreaming(ctx, params, req)
	}
	msg, err := p.client.Messages.New(ctx, params)
	// 若第三方兼容网关不支持 Anthropic OutputConfig，降级为纯文本重试（由上层 JSON 解析兜底）
	if err != nil && req.JSONSchema != nil && len(params.OutputConfig.Format.Schema) > 0 {
		params.OutputConfig = anthropic.OutputConfigParam{}
		msg, err = p.client.Messages.New(ctx, params)
	}
	if err != nil {
		return TurnResponse{}, fmt.Errorf("anthropic request failed: %w", err)
	}
	return parseAnthropicResponse(p.model, req.SystemPrompt, msg)
}

func (p *AnthropicProvider) completeStreaming(ctx context.Context, params anthropic.MessageNewParams, req TurnRequest) (TurnResponse, error) {
	stream := p.client.Messages.NewStreaming(ctx, params)
	defer stream.Close()

	var acc anthropic.Message
	var thinkingBuf strings.Builder

	for stream.Next() {
		ev := stream.Current()
		if err := acc.Accumulate(ev); err != nil {
			return TurnResponse{}, fmt.Errorf("anthropic accumulate stream: %w", err)
		}
		if ev.Type == "content_block_delta" {
			d := ev.AsContentBlockDelta().Delta
			switch d.Type {
			case "thinking_delta":
				if t := d.AsThinkingDelta().Thinking; t != "" {
					thinkingBuf.WriteString(t)
					req.OnDelta(StreamDelta{Kind: DeltaThinking, Text: t})
				}
			case "text_delta":
				if t := d.AsTextDelta().Text; t != "" {
					req.OnDelta(StreamDelta{Kind: DeltaText, Text: t})
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return TurnResponse{}, fmt.Errorf("anthropic stream failed: %w", err)
	}
	parsed, err := parseAnthropicResponse(p.model, req.SystemPrompt, &acc)
	if err != nil {
		return TurnResponse{}, err
	}
	parsed.Thinking = thinkingBuf.String()
	if src := formatSources(parsed.Citations); src != "" {
		req.OnDelta(StreamDelta{Kind: DeltaText, Text: src})
	}
	return parsed, nil
}

func buildAnthropicParams(model string, req TurnRequest) (anthropic.MessageNewParams, error) {
	maxTokens := int64(req.MaxTokens)
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}

	// 在单次请求内确定性映射所有 CallID，确保 tool_use.id 和 tool_result.tool_use_id 严格一致且合法
	idMap := make(map[string]string)
	nextSynthetic := 0
	resolveID := func(raw string) string {
		if mapped, ok := idMap[raw]; ok {
			return mapped
		}
		cleaned := sanitizeAnthropicID(raw)
		if cleaned == "" {
			nextSynthetic++
			cleaned = fmt.Sprintf("toolu_syn_%d", nextSynthetic)
		}
		idMap[raw] = cleaned
		return cleaned
	}

	var msgs []anthropic.MessageParam
	appendTurn := func(role anthropic.MessageParamRole, blocks []anthropic.ContentBlockParamUnion) {
		if len(blocks) == 0 {
			return
		}
		// 若与上一条消息同角色（例如 RoleTool 后紧跟 RoleUser），合并到同一轮满足 Claude 交替约束
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == role {
			msgs[len(msgs)-1].Content = append(msgs[len(msgs)-1].Content, blocks...)
			return
		}
		msgs = append(msgs, anthropic.MessageParam{
			Role:    role,
			Content: blocks,
		})
	}

	for _, m := range req.Messages {
		switch m.Role {
		case RoleUser:
			var blocks []anthropic.ContentBlockParamUnion
			if m.Content != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Content))
			}
			for _, a := range mediaAttachments(m.Images, m.Attachments) {
				if len(a.Data) == 0 || a.MIMEType == "" {
					continue
				}
				if strings.HasPrefix(a.MIMEType, "image/") {
					blocks = append(blocks, anthropic.NewImageBlockBase64(a.MIMEType, base64.StdEncoding.EncodeToString(a.Data)))
				} else if a.MIMEType == "application/pdf" {
					blocks = append(blocks, anthropic.NewDocumentBlock(anthropic.Base64PDFSourceParam{Data: base64.StdEncoding.EncodeToString(a.Data)}))
				}
			}
			appendTurn(anthropic.MessageParamRoleUser, blocks)
		case RoleAssistant:
			var blocks []anthropic.ContentBlockParamUnion
			if m.Content != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Content))
			}
			for _, tc := range m.ToolCalls {
				var inputObj any = map[string]any{}
				if len(tc.Arguments) > 0 && json.Valid(tc.Arguments) {
					var parsed any
					if err := json.Unmarshal(tc.Arguments, &parsed); err == nil && parsed != nil {
						inputObj = parsed
					}
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(resolveID(tc.ID), inputObj, tc.Name))
			}
			appendTurn(anthropic.MessageParamRoleAssistant, blocks)
		case RoleTool:
			blocks := make([]anthropic.ContentBlockParamUnion, 0, len(m.ToolResults))
			for _, tr := range m.ToolResults {
				b := anthropic.NewToolResultBlock(resolveID(tr.CallID), tr.Content, tr.IsError)
				if b.OfToolResult != nil {
					for _, a := range mediaAttachments(tr.Images, tr.Attachments) {
						if len(a.Data) > 0 && strings.HasPrefix(a.MIMEType, "image/") {
							b.OfToolResult.Content = append(b.OfToolResult.Content, anthropic.ToolResultBlockParamContentUnion{OfImage: anthropic.NewImageBlockBase64(a.MIMEType, base64.StdEncoding.EncodeToString(a.Data)).OfImage})
						}
					}
				}
				blocks = append(blocks, b)
			}
			appendTurn(anthropic.MessageParamRoleUser, blocks)
		}
	}

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: maxTokens,
		Messages:  msgs,
	}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.SystemPrompt}}
	}

	if len(req.Tools) > 0 {
		tools := make([]anthropic.ToolUnionParam, 0, len(req.Tools))
		for _, spec := range req.Tools {
			schemaMap, err := decodeSchemaObject(spec.InputSchema)
			if err != nil {
				return params, fmt.Errorf("tool %q schema: %w", spec.Name, err)
			}
			inputSchema := anthropic.ToolInputSchemaParam{
				Properties: schemaMap["properties"],
			}
			if reqSlice, ok := toStringSlice(schemaMap["required"]); ok {
				inputSchema.Required = reqSlice
			}
			tp := &anthropic.ToolParam{
				Name:        spec.Name,
				InputSchema: inputSchema,
			}
			if spec.Description != "" {
				tp.Description = param.NewOpt(spec.Description)
			}
			tools = append(tools, anthropic.ToolUnionParam{OfTool: tp})
		}
		params.Tools = tools
	}
	if req.WebSearch {
		// 服务端工具追加在函数工具之后，保持既有前缀稳定
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{
			OfWebSearchTool20250305: &anthropic.WebSearchTool20250305Param{MaxUses: param.NewOpt(int64(anthropicWebSearchMaxUses))},
		})
	}
	if len(params.Tools) > 0 {
		if req.DisableToolUse {
			none := anthropic.NewToolChoiceNoneParam()
			params.ToolChoice = anthropic.ToolChoiceUnionParam{OfNone: &none}
		}
	}

	if req.JSONSchema != nil && len(req.JSONSchema.Schema) > 0 {
		schemaMap, err := decodeSchemaObject(req.JSONSchema.Schema)
		if err != nil {
			return params, fmt.Errorf("json_schema: %w", err)
		}
		params.OutputConfig = anthropic.OutputConfigParam{
			Format: anthropic.JSONOutputFormatParam{
				Schema: schemaMap,
			},
		}
	}

	// 扩展思考档位映射：off=不设置；其余档位启用 ThinkingConfig 并按档位分配 BudgetTokens。
	// 启用思考时 MaxTokens 必须 > BudgetTokens，这里保证输出空间至少留 1024 token。
	switch req.ThinkingLevel {
	case ThinkingLow:
		budget := int64(1024)
		if maxTokens <= budget+1024 {
			maxTokens = budget + 1024
		}
		params.MaxTokens = maxTokens
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfEnabled: &anthropic.ThinkingConfigEnabledParam{BudgetTokens: budget}}
	case ThinkingMedium:
		budget := int64(8192)
		if maxTokens <= budget+1024 {
			maxTokens = budget + 1024
		}
		params.MaxTokens = maxTokens
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfEnabled: &anthropic.ThinkingConfigEnabledParam{BudgetTokens: budget}}
	case ThinkingHigh:
		budget := int64(16000)
		if maxTokens <= budget+1024 {
			maxTokens = budget + 1024
		}
		params.MaxTokens = maxTokens
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfEnabled: &anthropic.ThinkingConfigEnabledParam{BudgetTokens: budget}}
	case ThinkingOff:
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}}
	// ThinkingAuto / ""：保持默认（不设置，由模型决定）
	}

	// Anthropic API 在启用扩展思考时只接受 temperature=1，会拒绝自定义 temperature，故仅在未启用思考时透传。
	if req.Temperature != nil && params.Thinking.OfEnabled == nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}

	return params, nil
}

func parseAnthropicResponse(model, systemPrompt string, msg *anthropic.Message) (TurnResponse, error) {
	if msg == nil {
		return TurnResponse{}, fmt.Errorf("anthropic: nil response")
	}

	var textParts []string
	var calls []ToolCall
	var cites citationCollector

	// server_tool_use / web_search_tool_result 是服务端已执行完毕的原生搜索块，
	// 不转成本地 ToolCall（无需执行与配对），只从 text 块的 citations 中收集来源。
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			tb := block.AsText()
			if tb.Text != "" {
				textParts = append(textParts, tb.Text)
			}
			for _, c := range tb.Citations {
				if c.Type == "web_search_result_location" {
					cites.add(c.URL, c.Title)
				}
			}
		case "tool_use":
			tu := block.AsToolUse()
			args := tu.Input
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			calls = append(calls, ToolCall{
				ID:        tu.ID,
				Name:      tu.Name,
				Arguments: args,
			})
		}
	}

	// pause_turn：服务端工具循环达到迭代上限被暂停，按截断处理交由上层自动续写
	truncated := msg.StopReason == anthropic.StopReasonMaxTokens || msg.StopReason == anthropic.StopReasonPauseTurn
	calls, stopReason, decided := dropTruncatedToolCalls(calls, truncated)
	if !decided {
		stopReason = StopOther
		switch msg.StopReason {
		case anthropic.StopReasonEndTurn:
			stopReason = StopEndTurn
		case anthropic.StopReasonMaxTokens, anthropic.StopReasonPauseTurn:
			stopReason = StopMaxTokens
		}
	}

	// Anthropic 账单规则：InputTokens 不含缓存读写，必须与 CacheRead / CacheWrite 独立相加
	return TurnResponse{
		// Anthropic 会在引用处把一段话拆成多个 text 块，直接拼接才能还原原文（与流式 text_delta 一致）
		Text:      strings.Join(textParts, "") + formatSources(cites.cites),
		Citations: cites.cites,
		ToolCalls: calls,
		Usage: NormalizedUsage{
			UncachedInput: int(msg.Usage.InputTokens),
			CacheRead:     int(msg.Usage.CacheReadInputTokens),
			CacheWrite:    int(msg.Usage.CacheCreationInputTokens),
			Output:        int(msg.Usage.OutputTokens),
		},
		StopReason: stopReason,
		ProviderMeta: &ProviderMeta{
			Provider:         "anthropic",
			Model:            model,
			SystemPromptHash: HashSystemPrompt(systemPrompt),
		},
	}, nil
}

// sanitizeAnthropicID 仅保留 Claude 允许的 [a-zA-Z0-9_-] 字符。
func sanitizeAnthropicID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func toStringSlice(v any) ([]string, bool) {
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out, true
}
