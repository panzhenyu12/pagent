package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

// OpenAIResponsesConfig 配置 OpenAI Responses API 适配器。
type OpenAIResponsesConfig struct {
	APIKey          string
	BaseURL         string
	Model           string
	DisableChaining bool // 为 true 时始终走无状态全量重放（兼容不支持 previous_response_id 的中转）
}

// OpenAIResponsesProvider 实现基于官方 openai-go/responses 的协议适配器。
// 核心特性：
//   - 同厂商、同模型、同 SystemPrompt 连续对话时，自动通过 previous_response_id 仅发送增量项；
//   - 一旦会话中途切换过其他 Provider/Model、触发压缩或修改 SystemPrompt，自动回退到完整 Canonical History 全量重放。
type OpenAIResponsesProvider struct {
	client         openai.Client
	model          string
	enableChaining atomic.Bool
}

// NewOpenAIResponsesProvider 创建 Responses API 适配器实例。
func NewOpenAIResponsesProvider(cfg OpenAIResponsesConfig) (*OpenAIResponsesProvider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("openai_responses: api key is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("openai_responses: model is required")
	}
	opts := []option.RequestOption{
		option.WithAPIKey(cfg.APIKey),
		option.WithMiddleware(sseKeepAliveSanitizer()),
	}
	base := strings.TrimSpace(cfg.BaseURL)
	if base != "" {
		opts = append(opts, option.WithBaseURL(base))
	} else {
		base = os.Getenv("OPENAI_BASE_URL") // SDK fallback
	}
	p := &OpenAIResponsesProvider{
		client: openai.NewClient(opts...),
		model:  cfg.Model,
	}
	u, err := url.Parse(base)
	official := base == "" || err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.openai.com")
	p.enableChaining.Store(official && !cfg.DisableChaining && cfg.Model != "deepseek-flash")
	return p, nil
}

func (p *OpenAIResponsesProvider) Name() string  { return "openai_responses" }
func (p *OpenAIResponsesProvider) Model() string { return p.model }

// SupportsWebSearch 表示 Responses 协议支持服务端 web_search 工具。
func (p *OpenAIResponsesProvider) SupportsWebSearch() bool { return p.model != "deepseek-flash" }

// Complete 执行一次 Responses API 调用，并自动决策增量续接或无状态全量重放。
// 当 req.OnDelta 非空时自动走官方 SDK 原生流式接口，实时回调 reasoning summary（思考）与 output_text 增量。
// 若中转网关拒绝 previous_response_id，自动降级为无状态全量重放并记住该能力（自愈，不中断任务）。
func (p *OpenAIResponsesProvider) Complete(ctx context.Context, req TurnRequest) (TurnResponse, error) {
	params, err := buildOpenAIResponsesParams(p.model, p.enableChaining.Load(), req)
	if err != nil {
		return TurnResponse{}, fmt.Errorf("openai_responses build params: %w", err)
	}
	if req.OnDelta != nil {
		return p.completeStreaming(ctx, params, req)
	}
	resp, err := p.client.Responses.New(ctx, params)
	if err != nil && !param.IsOmitted(params.PreviousResponseID) && strings.Contains(err.Error(), "previous_response_id") {
		p.enableChaining.Store(false)
		params, err = buildOpenAIResponsesParams(p.model, false, req)
		if err != nil {
			return TurnResponse{}, fmt.Errorf("openai_responses build fallback params: %w", err)
		}
		resp, err = p.client.Responses.New(ctx, params)
	}
	if err != nil && dropUnsupportedReasoning(&params, err) {
		resp, err = p.client.Responses.New(ctx, params)
	}
	// 若中转网关不支持 text.format json_schema，依次降级为 json_object / 普通文本
	if err != nil && req.JSONSchema != nil && params.Text.Format.OfJSONSchema != nil {
		params.Text.Format = responses.ResponseFormatTextConfigUnionParam{
			OfJSONObject: &shared.ResponseFormatJSONObjectParam{},
		}
		resp, err = p.client.Responses.New(ctx, params)
	}
	if err != nil && req.JSONSchema != nil && params.Text.Format.OfJSONObject != nil {
		params.Text = responses.ResponseTextConfigParam{}
		resp, err = p.client.Responses.New(ctx, params)
	}
	// 若推理模型 / 中转网关拒绝自定义 temperature，自动去掉后重试（自愈，不中断任务）
	if err != nil && !param.IsOmitted(params.Temperature) && strings.Contains(err.Error(), "temperature") {
		params.Temperature = param.Opt[float64]{}
		resp, err = p.client.Responses.New(ctx, params)
	}
	if err != nil {
		return TurnResponse{}, fmt.Errorf("openai_responses request failed: %w", err)
	}
	return parseOpenAIResponsesResponse(p.model, req.SystemPrompt, resp)
}

// Only relax an explicitly rejected optional parameter. Never retry a
// network error or a failed stream after emitting deltas.
func dropUnsupportedReasoning(params *responses.ResponseNewParams, err error) bool {
	var api *openai.Error
	if !errors.As(err, &api) || (api.StatusCode != 400 && api.StatusCode != 422) {
		return false
	}
	field := strings.ToLower(api.Param)
	message := strings.ToLower(api.Message + " " + api.Code)
	if !strings.Contains(message, "unsupported") && !strings.Contains(message, "not support") && !strings.Contains(message, "unknown") && !strings.Contains(message, "unrecognized") && !strings.Contains(message, "not allowed") {
		return false
	}
	if field == "" {
		field = message
	}
	if strings.Contains(field, "summary") {
		if params.Reasoning.Summary == "" {
			return false
		}
		params.Reasoning.Summary = ""
		return true
	}
	if !strings.Contains(field, "reasoning") || params.Reasoning.Effort == "" && params.Reasoning.Summary == "" {
		return false
	}
	params.Reasoning = shared.ReasoningParam{}
	return true
}

func (p *OpenAIResponsesProvider) completeStreaming(ctx context.Context, params responses.ResponseNewParams, req TurnRequest) (TurnResponse, error) {
	resp, err := p.runResponsesStream(ctx, params, req)
	if err != nil && !param.IsOmitted(params.PreviousResponseID) && strings.Contains(err.Error(), "previous_response_id") {
		p.enableChaining.Store(false)
		var buildErr error
		params, buildErr = buildOpenAIResponsesParams(p.model, false, req)
		if buildErr != nil {
			return TurnResponse{}, fmt.Errorf("openai_responses build fallback params: %w", buildErr)
		}
		resp, err = p.runResponsesStream(ctx, params, req)
	}
	for err != nil && dropUnsupportedReasoning(&params, err) {
		resp, err = p.runResponsesStream(ctx, params, req)
	}
	if err != nil && !param.IsOmitted(params.Temperature) && strings.Contains(err.Error(), "temperature") {
		params.Temperature = param.Opt[float64]{}
		resp, err = p.runResponsesStream(ctx, params, req)
	}
	return resp, err
}

func (p *OpenAIResponsesProvider) runResponsesStream(ctx context.Context, params responses.ResponseNewParams, req TurnRequest) (TurnResponse, error) {
	stream := p.client.Responses.NewStreaming(ctx, params)
	defer stream.Close()

	var completed *responses.Response
	var thinkingBuf strings.Builder

	for stream.Next() {
		ev := stream.Current()
		switch ev.Type {
		case "response.reasoning_summary_text.delta":
			d := ev.AsResponseReasoningSummaryTextDelta().Delta
			if d != "" {
				thinkingBuf.WriteString(d)
				req.OnDelta(StreamDelta{Kind: DeltaThinking, Text: d})
			}
		case "response.reasoning_text.delta":
			// 兼容部分推理网关直接发送 response.reasoning_text.delta
			var raw struct {
				Delta string `json:"delta"`
			}
			if err := json.Unmarshal([]byte(ev.RawJSON()), &raw); err == nil && raw.Delta != "" {
				thinkingBuf.WriteString(raw.Delta)
				req.OnDelta(StreamDelta{Kind: DeltaThinking, Text: raw.Delta})
			}
		case "response.output_text.delta":
			d := ev.AsResponseOutputTextDelta().Delta
			if d != "" {
				req.OnDelta(StreamDelta{Kind: DeltaText, Text: d})
			}
		case "response.completed":
			r := ev.AsResponseCompleted().Response
			completed = &r
		case "response.incomplete":
			r := ev.AsResponseIncomplete().Response
			completed = &r
		case "response.failed":
			r := ev.AsResponseFailed().Response
			return TurnResponse{}, fmt.Errorf("openai_responses failed: %s", r.Error.Message)
		}
	}
	if err := stream.Err(); err != nil {
		return TurnResponse{}, fmt.Errorf("openai_responses stream failed: %w", err)
	}
	if completed == nil {
		return TurnResponse{}, fmt.Errorf("openai_responses stream ended without completed response")
	}
	parsed, err := parseOpenAIResponsesResponse(p.model, req.SystemPrompt, completed)
	if err != nil {
		return TurnResponse{}, err
	}
	if thinkingBuf.Len() > 0 {
		parsed.Thinking = thinkingBuf.String()
		if p.model == "deepseek-flash" && parsed.ProviderMeta.ReasoningContent == "" {
			parsed.ProviderMeta.ReasoningContent = parsed.Thinking
		}
	}
	if src := formatSources(parsed.Citations); src != "" {
		req.OnDelta(StreamDelta{Kind: DeltaText, Text: src})
	}
	return parsed, nil
}

// findResponsesChainPoint 检查是否可以安全使用 previous_response_id 做增量续接。
// 必须同时满足：最后一条 Assistant 消息由本协议+同模型产生、ResponseID 非空、且 SystemPrompt 指纹未变。
func findResponsesChainPoint(model string, enableChaining bool, req TurnRequest) (prevID string, startIdx int) {
	if !enableChaining || len(req.Messages) == 0 {
		return "", 0
	}
	lastAsstIdx := -1
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == RoleAssistant {
			lastAsstIdx = i
			break
		}
	}
	if lastAsstIdx < 0 || lastAsstIdx >= len(req.Messages)-1 {
		return "", 0
	}
	meta := req.Messages[lastAsstIdx].ProviderMeta
	if meta == nil ||
		meta.Provider != "openai_responses" ||
		meta.Model != model ||
		meta.ResponseID == "" ||
		meta.SystemPromptHash != HashSystemPrompt(req.SystemPrompt) {
		return "", 0
	}
	return meta.ResponseID, lastAsstIdx + 1
}

func buildOpenAIResponsesParams(model string, enableChaining bool, req TurnRequest) (responses.ResponseNewParams, error) {
	flash := model == "deepseek-flash"
	prevID, startIdx := findResponsesChainPoint(model, enableChaining && !flash, req)

	items := make(responses.ResponseInputParam, 0, len(req.Messages)-startIdx)
	for _, m := range req.Messages[startIdx:] {
		switch m.Role {
		case RoleUser:
			if len(m.Images) == 0 && len(m.Attachments) == 0 {
				items = append(items, responses.ResponseInputItemParamOfMessage(m.Content, responses.EasyInputMessageRoleUser))
				break
			}
			parts := make(responses.ResponseInputMessageContentListParam, 0, 1+len(m.Images)+len(m.Attachments))
			if m.Content != "" {
				parts = append(parts, responses.ResponseInputContentUnionParam{OfInputText: &responses.ResponseInputTextParam{Text: m.Content}})
			}
			for _, a := range mediaAttachments(m.Images, m.Attachments) {
				if len(a.Data) == 0 {
					continue
				}
				enc := base64.StdEncoding.EncodeToString(a.Data)
				if strings.HasPrefix(a.MIMEType, "image/") {
					parts = append(parts, responses.ResponseInputContentUnionParam{OfInputImage: &responses.ResponseInputImageParam{ImageURL: param.NewOpt("data:" + a.MIMEType + ";base64," + enc), Detail: responses.ResponseInputImageDetailAuto}})
				} else {
					parts = append(parts, responses.ResponseInputContentUnionParam{OfInputFile: &responses.ResponseInputFileParam{FileData: param.NewOpt("data:" + a.MIMEType + ";base64," + enc), Filename: param.NewOpt(a.Filename)}})
				}
			}
			items = append(items, responses.ResponseInputItemParamOfMessage(parts, responses.EasyInputMessageRoleUser))
		case RoleAssistant:
			if meta := m.ProviderMeta; flash && req.ThinkingLevel != ThinkingOff && meta != nil && meta.Provider == "openai_responses" && meta.Model == model && meta.ReasoningContent != "" {
				// openai-go v1 has no typed reasoning.content input field.
				item := responses.ResponseInputItemParamOfReasoning(fmt.Sprintf("rs_%d", len(items)), []responses.ResponseReasoningItemSummaryParam{})
				item.OfReasoning.SetExtraFields(map[string]any{"content": []map[string]string{{"type": "reasoning_text", "text": meta.ReasoningContent}}})
				items = append(items, item)
			}
			if m.Content != "" {
				items = append(items, responses.ResponseInputItemParamOfMessage(
					m.Content,
					responses.EasyInputMessageRoleAssistant,
				))
			}
			for _, tc := range m.ToolCalls {
				argsStr := string(tc.Arguments)
				if strings.TrimSpace(argsStr) == "" {
					argsStr = "{}"
				}
				items = append(items, responses.ResponseInputItemParamOfFunctionCall(argsStr, tc.ID, tc.Name))
			}
		case RoleTool:
			var attachments []Attachment
			for _, tr := range m.ToolResults {
				items = append(items, responses.ResponseInputItemParamOfFunctionCallOutput(tr.CallID, tr.Content))
				attachments = append(attachments, mediaAttachments(tr.Images, tr.Attachments)...)
			}
			if len(attachments) > 0 {
				parts := make(responses.ResponseInputMessageContentListParam, 0, len(attachments))
				for _, a := range attachments {
					if len(a.Data) == 0 {
						continue
					}
					enc := base64.StdEncoding.EncodeToString(a.Data)
					if strings.HasPrefix(a.MIMEType, "image/") {
						parts = append(parts, responses.ResponseInputContentUnionParam{OfInputImage: &responses.ResponseInputImageParam{ImageURL: param.NewOpt("data:" + a.MIMEType + ";base64," + enc), Detail: responses.ResponseInputImageDetailAuto}})
					} else {
						parts = append(parts, responses.ResponseInputContentUnionParam{OfInputFile: &responses.ResponseInputFileParam{FileData: param.NewOpt("data:" + a.MIMEType + ";base64," + enc), Filename: param.NewOpt(a.Filename)}})
					}
				}
				if len(parts) > 0 {
					items = append(items, responses.ResponseInputItemParamOfMessage(parts, responses.EasyInputMessageRoleUser))
				}
			}
		}
	}

	params := responses.ResponseNewParams{
		Model: shared.ResponsesModel(model),
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: items,
		},
	}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		params.Instructions = param.NewOpt(req.SystemPrompt)
	}
	if prevID != "" {
		params.PreviousResponseID = param.NewOpt(prevID)
	}
	if req.MaxTokens > 0 {
		params.MaxOutputTokens = param.NewOpt(int64(req.MaxTokens))
	}
	if flash {
		switch req.ThinkingLevel {
		case ThinkingOff:
			params.Reasoning.Effort = "none"
		case ThinkingLow:
			params.Reasoning.Effort = shared.ReasoningEffortLow
		case ThinkingMedium, ThinkingHigh:
			params.Reasoning.Effort = shared.ReasoningEffortHigh
		}
	} else {
		// Learning and other non-streaming calls use the same configured
		// effort as a normal turn, including when replaying a rejected chain.
		switch req.ThinkingLevel {
		case ThinkingLow, ThinkingMedium, ThinkingHigh:
			params.Reasoning.Effort = shared.ReasoningEffort(req.ThinkingLevel)
		}
		if req.OnDelta != nil && req.ThinkingLevel != ThinkingOff {
			params.Reasoning.Summary = shared.ReasoningSummaryAuto
		}
	}
	if req.Temperature != nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}

	if len(req.Tools) > 0 {
		tools := make([]responses.ToolUnionParam, 0, len(req.Tools))
		for _, spec := range req.Tools {
			schemaMap, err := decodeSchemaObject(spec.InputSchema)
			if err != nil {
				return params, fmt.Errorf("tool %q schema: %w", spec.Name, err)
			}
			tu := responses.ToolParamOfFunction(spec.Name, schemaMap, false)
			if spec.Description != "" && tu.OfFunction != nil {
				tu.OfFunction.Description = param.NewOpt(spec.Description)
			}
			tools = append(tools, tu)
		}
		params.Tools = tools
	}
	if req.WebSearch && !flash {
		// SDK v1 只内置 web_search_preview 常量；正式版类型名为 "web_search"（网关实测 preview 版不稳定）
		params.Tools = append(params.Tools, responses.ToolUnionParam{
			OfWebSearchPreview: &responses.WebSearchToolParam{Type: responses.WebSearchToolType("web_search")},
		})
	}
	if len(params.Tools) > 0 {
		if req.DisableToolUse {
			params.ToolChoice = responses.ResponseNewParamsToolChoiceUnion{
				OfToolChoiceMode: param.NewOpt(responses.ToolChoiceOptionsNone),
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
			fmtParam := responses.ResponseFormatTextConfigParamOfJSONSchema(name, schemaMap)
			if fmtParam.OfJSONSchema != nil {
				fmtParam.OfJSONSchema.Strict = param.NewOpt(req.JSONSchema.Strict)
			}
			params.Text = responses.ResponseTextConfigParam{Format: fmtParam}
		} else {
			params.Text = responses.ResponseTextConfigParam{
				Format: responses.ResponseFormatTextConfigUnionParam{
					OfJSONObject: &shared.ResponseFormatJSONObjectParam{},
				},
			}
		}
	}

	return params, nil
}

func parseOpenAIResponsesResponse(model, systemPrompt string, r *responses.Response) (TurnResponse, error) {
	if r == nil {
		return TurnResponse{}, fmt.Errorf("openai_responses: nil response")
	}

	var textParts []string
	var calls []ToolCall
	var cites citationCollector
	var reasoningText strings.Builder

	// web_search_call 是服务端已执行完毕的原生搜索项，不转成本地 ToolCall，只从 url_citation 注解收集来源。
	for _, item := range r.Output {
		switch item.Type {
		case "reasoning":
			if model == "deepseek-flash" {
				var raw struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				}
				if err := json.Unmarshal([]byte(item.RawJSON()), &raw); err != nil {
					return TurnResponse{}, fmt.Errorf("decode reasoning item: %w", err)
				}
				for _, part := range raw.Content {
					reasoningText.WriteString(part.Text)
				}
			}
		case "message":
			msg := item.AsMessage()
			for _, c := range msg.Content {
				if c.Type == "output_text" && c.Text != "" {
					textParts = append(textParts, c.Text)
				}
				for _, a := range c.Annotations {
					if a.Type == "url_citation" {
						cites.add(a.URL, a.Title)
					}
				}
			}
		case "function_call":
			fc := item.AsFunctionCall()
			args := strings.TrimSpace(fc.Arguments)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, ToolCall{
				ID:        fc.CallID,
				Name:      fc.Name,
				Arguments: json.RawMessage(args),
			})
		}
	}

	// Responses 账单规则：InputTokens 已含 CachedTokens，OutputTokens 已含 ReasoningTokens
	cached := int(r.Usage.InputTokensDetails.CachedTokens)
	uncached := max(0, int(r.Usage.InputTokens)-cached)
	reasoning := int(r.Usage.OutputTokensDetails.ReasoningTokens)

	truncated := r.Status == "incomplete" && r.IncompleteDetails.Reason == "max_output_tokens"
	calls, stopReason, decided := dropTruncatedToolCalls(calls, truncated)
	if !decided {
		stopReason = StopEndTurn
	}

	return TurnResponse{
		Thinking:  reasoningText.String(),
		Text:      strings.Join(textParts, "\n") + formatSources(cites.cites),
		Citations: cites.cites,
		ToolCalls: calls,
		Usage: NormalizedUsage{
			UncachedInput: uncached,
			CacheRead:     cached,
			Output:        int(r.Usage.OutputTokens),
			Reasoning:     reasoning,
		},
		StopReason: stopReason,
		ProviderMeta: &ProviderMeta{
			Provider:         "openai_responses",
			ReasoningContent: reasoningText.String(),
			Model:            model,
			ResponseID:       r.ID,
			SystemPromptHash: HashSystemPrompt(systemPrompt),
		},
	}, nil
}
