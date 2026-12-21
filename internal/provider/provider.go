package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// Role 表示规范对话历史（Canonical History）中的消息角色。
// 注意：刻意不包含 "system"，因为 Anthropic / Gemini / OpenAI Responses 都将系统提示词
// 作为顶层独立参数，而非混在消息数组里。抽离到 TurnRequest.SystemPrompt 可让所有适配器保持一致。
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// StopReason 归一化不同模型厂商的结束原因，供内层循环（RunTurn）做确定性决策。
type StopReason string

const (
	StopEndTurn   StopReason = "end_turn"   // 模型完成最终文本回答
	StopToolUse   StopReason = "tool_use"   // 模型请求调用一个或多个工具
	StopMaxTokens StopReason = "max_tokens" // 达到单次输出长度上限被截断
	StopOther     StopReason = "other"      // 其他结束原因（如安全过滤、未知值）
)

// ToolSpec 是发送给大模型的工具声明（只包含模型可见的 schema，不含后端 Handler）。
// 由 internal/tool.Registry 按注册顺序切片生成，严禁从 Go map 无序遍历生成，以保护 Prefix Cache。
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"` // 标准 JSON Schema object
}

// ToolCall 表示模型在单轮响应中发起的一次工具调用请求。
type ToolCall struct {
	ID        string          `json:"id"`        // 用于与 ToolResult 强配对（OpenAI call_id / Claude tool_use.id）
	Name      string          `json:"name"`      // 工具名称（Gemini FunctionResponse 强依赖此字段）
	Arguments json.RawMessage `json:"arguments"` // 原始 JSON 参数；不提前反序列化，交由 Guard 做规范化指纹与工具校验

	// ThoughtSignature 保存 Gemini 2.5/3 在工具调用 part 上返回的思考签名。
	// 同一模型连续调用时由 Gemini Adapter 原样回传；若会话中途切换到其他 Provider 则自动忽略。
	ThoughtSignature []byte `json:"thought_signature,omitempty"`
}

// ToolResult 表示后端执行完某次 ToolCall 后回传给模型的结果。
// 同时保留 CallID 与 ToolName，保证跨协议转换（尤其是中途切换模型）时零信息丢失。
// ImagePart is an optional inline image attached to a canonical message or tool result.
// Callers should keep Data bounded; session persistence intentionally omits the raw bytes.
type ImagePart struct {
	MIMEType string `json:"mime_type"`
	Data     []byte `json:"-"`
}

type ToolResult struct {
	CallID      string       `json:"call_id"`
	ToolName    string       `json:"tool_name"`
	Content     string       `json:"content"`
	IsError     bool         `json:"is_error,omitempty"` // Anthropic 支持原生 is_error 标记；其他厂商由文本 JSON 表达
	Images      []ImagePart  `json:"-"`
	Attachments []Attachment `json:"-"`
}

// ProviderMeta 记录产生某条 Assistant 消息的厂商私有元数据。
// 设计原则：它是“可选加速/增强信息”，绝不能成为核心循环的强依赖——
// 一旦用户在会话中途切换 Provider/Model 或修改 SystemPrompt，新适配器直接忽略它并全量重放 Canonical History。
type ProviderMeta struct {
	ReasoningContent string `json:"reasoning_content,omitempty"`  // DeepSeek tool history, same model only
	Provider         string `json:"provider,omitempty"`           // e.g. "openai_responses", "openai_chat", "anthropic", "gemini"
	Model            string `json:"model,omitempty"`              // 实际生成该轮响应的模型名
	ResponseID       string `json:"response_id,omitempty"`        // OpenAI Responses API 的 response.id，用于 previous_response_id 续接
	SystemPromptHash string `json:"system_prompt_hash,omitempty"` // 用于校验续接 previous_response_id 时系统提示词是否发生变化
}

// Message 是 Session 持久持有的规范消息（单一真相源）。
// 约定：
//   - RoleUser:      使用 Content
//   - RoleAssistant: 使用 Content（可选）和/或 ToolCalls（可选），以及 ProviderMeta
//   - RoleTool:      使用 ToolResults（将单步并行 N 个工具结果打包在一起，天然满足配对与交替约束）
type Message struct {
	Role         Role          `json:"role"`
	Content      string        `json:"content,omitempty"`
	ToolCalls    []ToolCall    `json:"tool_calls,omitempty"`
	ToolResults  []ToolResult  `json:"tool_results,omitempty"`
	ProviderMeta *ProviderMeta `json:"provider_meta,omitempty"`
	Images       []ImagePart   `json:"-"`
	Attachments  []Attachment  `json:"-"`
}

// NewUserMessage 构造一条用户消息。
func NewUserMessage(text string) Message {
	return Message{Role: RoleUser, Content: text}
}

// NewUserImageMessage constructs a user turn with optional text and images.
func NewUserImageMessage(text string, images []ImagePart) Message {
	cp := append([]ImagePart(nil), images...)
	return Message{Role: RoleUser, Content: text, Images: cp}
}

// NewAssistantMessage 从 TurnResponse 构造一条规范的助手消息。
func NewAssistantMessage(resp TurnResponse) Message {
	var calls []ToolCall
	if len(resp.ToolCalls) > 0 {
		calls = make([]ToolCall, len(resp.ToolCalls))
		copy(calls, resp.ToolCalls)
	}
	var meta *ProviderMeta
	if resp.ProviderMeta != nil {
		m := *resp.ProviderMeta
		meta = &m
	}
	return Message{
		Role:         RoleAssistant,
		Content:      resp.Text,
		ToolCalls:    calls,
		ProviderMeta: meta,
	}
}

// NewToolResultsMessage 将同一轮并行执行完的全部工具结果打包为一条规范的 RoleTool 消息。
func NewToolResultsMessage(results []ToolResult) Message {
	cp := make([]ToolResult, len(results))
	copy(cp, results)
	return Message{
		Role:        RoleTool,
		ToolResults: cp,
	}
}

// NormalizedUsage 是跨厂商归一化后的单次或累计 Token 账单。
// 关键不变量：
//  1. UncachedInput、CacheRead、CacheWrite 三者互不重叠，总输入 = 三者之和。
//  2. Output 已经包含 Reasoning（思考 token），计算费用时按 Output 计，Reasoning 仅用于观测展示。
type NormalizedUsage struct {
	UncachedInput int `json:"uncached_input"`
	CacheRead     int `json:"cache_read"`
	CacheWrite    int `json:"cache_write"`
	Output        int `json:"output"`
	Reasoning     int `json:"reasoning,omitempty"`
}

// TotalInput 返回总输入 Token（未命中缓存 + 缓存读取 + 缓存写入）。
func (u NormalizedUsage) TotalInput() int {
	return u.UncachedInput + u.CacheRead + u.CacheWrite
}

// TotalTokens 返回总 Token 消耗（总输入 + 总输出）。
func (u NormalizedUsage) TotalTokens() int {
	return u.TotalInput() + u.Output
}

// Add 将另一笔 Usage 累加到当前 Usage，返回新值（值语义，无副作用）。
func (u NormalizedUsage) Add(other NormalizedUsage) NormalizedUsage {
	return NormalizedUsage{
		UncachedInput: u.UncachedInput + other.UncachedInput,
		CacheRead:     u.CacheRead + other.CacheRead,
		CacheWrite:    u.CacheWrite + other.CacheWrite,
		Output:        u.Output + other.Output,
		Reasoning:     u.Reasoning + other.Reasoning,
	}
}

// CacheHitRatio 返回输入 Token 的前缀缓存命中率（0.0 ~ 1.0）。
func (u NormalizedUsage) CacheHitRatio() float64 {
	totalIn := u.TotalInput()
	if totalIn <= 0 {
		return 0
	}
	return float64(u.CacheRead) / float64(totalIn)
}

// UsageWeights 定义加权预算折算系数（用于 LoopGuard 将不同类型的 Token 折算为统一预算单位）。
// 以 1 个 UncachedInput token 为 1.0 基准单位：
//   - CacheRead 通常只需 0.1~0.25x 成本
//   - CacheWrite（Anthropic）通常约 1.25x 成本
//   - Output（含思考）通常约 3~5x 成本
type UsageWeights struct {
	UncachedInput float64
	CacheRead     float64
	CacheWrite    float64
	Output        float64
}

// DefaultUsageWeights 返回一套贴近主流大模型定价比例的默认加权系数。
func DefaultUsageWeights() UsageWeights {
	return UsageWeights{
		UncachedInput: 1.0,
		CacheRead:     0.2,
		CacheWrite:    1.25,
		Output:        4.0,
	}
}

// WeightedUnits 将 NormalizedUsage 按给定权重折算为预算单位。
func (u NormalizedUsage) WeightedUnits(w UsageWeights) float64 {
	return float64(u.UncachedInput)*w.UncachedInput +
		float64(u.CacheRead)*w.CacheRead +
		float64(u.CacheWrite)*w.CacheWrite +
		float64(u.Output)*w.Output
}

// HashSystemPrompt 对 SystemPrompt 计算简短稳定指纹，供 Responses API 判定 previous_response_id 是否可安全续接。
func HashSystemPrompt(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:8])
}

// StreamDeltaKind 标识流式回调中单个增量块的类型（思考过程 vs 正式回答文本）。
type StreamDeltaKind string

const (
	DeltaThinking StreamDeltaKind = "thinking"
	DeltaText     StreamDeltaKind = "text"
)

// StreamDelta 是模型流式生成期间推送给上层的增量片段。
type StreamDelta struct {
	Kind StreamDeltaKind
	Text string
}

// JSONSchemaSpec 描述协议级结构化 JSON 输出约束（Structured Outputs / JSON Mode）。
type JSONSchemaSpec struct {
	Name   string          // Schema 名称（OpenAI Responses / Chat Completions 必填）
	Schema json.RawMessage // 标准 JSON Schema；为空时退回通用 json_object 模式
	Strict bool            // 是否启用严格 Schema 校验
}

// ThinkingLevel 控制模型扩展思考（Extended Thinking / Reasoning）的开启档位。
// 各 provider 映射规则：
//   - Anthropic      : off → 不加 ThinkingConfig；其余 → ThinkingConfig{Type:"enabled", BudgetTokens: N}
//   - OpenAI Responses: off → Reasoning{Effort:""}；low/auto → "low"；medium → "medium"；high → "high"
//   - Gemini          : off → ThinkingConfig{ThinkingBudget:-1}；low→512；medium→8192；high→24576；auto→0（模型自决）
//   - OpenAI Chat     : DeepSeek Flash 使用 thinking 和 reasoning_effort，其他模型不变
type ThinkingLevel string

const (
	ThinkingOff    ThinkingLevel = "off"    // 关闭扩展思考
	ThinkingAuto   ThinkingLevel = "auto"   // 由模型自主决定思考量（provider 默认行为）
	ThinkingLow    ThinkingLevel = "low"    // 低预算（快速/省钱）
	ThinkingMedium ThinkingLevel = "medium" // 中等预算
	ThinkingHigh   ThinkingLevel = "high"   // 高预算（深度推理）
)

// TurnRequest 是 Agent 内层循环发往任意 Provider 的统一请求。
type TurnRequest struct {
	SystemPrompt string     // 顶层系统提示词
	Messages     []Message  // 完整的规范对话历史（不可在 Provider 内原地修改）
	Tools        []ToolSpec // 有序工具声明切片；为空时表示不声明任何工具
	// DisableToolUse 为 true 时保留 Tools 声明但强制 tool_choice=none（用于熔断收尾 / 输出续写）。
	DisableToolUse bool
	// WebSearch 为 true 时，在支持的协议上额外声明厂商原生（服务端执行）联网搜索工具。
	WebSearch  bool
	MaxTokens  int               // 可选单次输出上限；<=0 时由 Provider 使用安全默认值
	JSONSchema *JSONSchemaSpec   // 可选：启用协议级结构化 JSON 输出
	OnDelta    func(StreamDelta) // 可选流式回调
	// Temperature 可选采样温度：nil 表示沿用 Provider 默认值；非 nil（含 0.0）表示显式指定。
	Temperature *float64
	// ThinkingLevel 控制扩展思考档位；零值（""）等同于 ThinkingAuto，各 provider 保持现有默认行为。
	ThinkingLevel ThinkingLevel
}

// dropTruncatedToolCalls 处理「输出被 max_tokens 截断」时的工具调用，防止 Agent 以残缺参数执行工具：
//   - 生成在输出末尾被切断，因此最后一个调用必然不完整，一律丢弃。注意不能只靠 json.Valid 判断：
//     anthropic-sdk-go 的流式 Accumulate 会把截断的半截 input 替换成 "{}"，看起来是合法 JSON；
//   - 其余参数不是合法 JSON 的调用也一并丢弃。
//
// 若截断后没有剩余的完整调用，返回 StopMaxTokens 让上层感知截断并续写；否则返回 StopToolUse。
func dropTruncatedToolCalls(calls []ToolCall, truncated bool) ([]ToolCall, StopReason, bool) {
	if !truncated {
		if len(calls) > 0 {
			return calls, StopToolUse, true
		}
		return calls, "", false
	}
	if len(calls) > 0 {
		calls = calls[:len(calls)-1]
	}
	kept := calls[:0:0]
	for _, c := range calls {
		if json.Valid(c.Arguments) {
			kept = append(kept, c)
		}
	}
	if len(kept) > 0 {
		return kept, StopToolUse, true
	}
	return nil, StopMaxTokens, true
}

// Citation 是原生联网搜索返回的引用来源。
type Citation struct {
	URL   string
	Title string
}

// WebSearchCapable 由支持原生联网搜索的 Provider 实现，供 CLI 展示能力与提示。
type WebSearchCapable interface {
	SupportsWebSearch() bool
}

// SupportsWebSearch 判断 Provider 是否支持原生联网搜索。
func SupportsWebSearch(p Provider) bool {
	ws, ok := p.(WebSearchCapable)
	return ok && ws.SupportsWebSearch()
}

// formatSources 将去重后的引用来源格式化为追加在正文末尾的 Markdown 列表（无引用时返回空串）。
// 来源写入正文（而非仅存于元数据）使其进入 Canonical History：跨协议切换后模型依然能看到并继续打开这些 URL。
func formatSources(cites []Citation) string {
	if len(cites) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nSources:")
	for _, c := range cites {
		title := strings.TrimSpace(c.Title)
		if title == "" {
			title = c.URL
		}
		fmt.Fprintf(&b, "\n- [%s](%s)", title, c.URL)
	}
	return b.String()
}

// citationCollector 按首次出现顺序收集去重的引用来源。
type citationCollector struct {
	seen  map[string]bool
	cites []Citation
}

func (c *citationCollector) add(url, title string) {
	url = strings.TrimSpace(url)
	if url == "" {
		return
	}
	if c.seen == nil {
		c.seen = make(map[string]bool)
	}
	if c.seen[url] {
		return
	}
	c.seen[url] = true
	c.cites = append(c.cites, Citation{URL: url, Title: title})
}

// TurnResponse 是 Provider 归一化后的统一单步响应。
type TurnResponse struct {
	Text         string
	Citations    []Citation // 原生联网搜索的引用来源（已以 Sources 列表形式追加到 Text 末尾）
	Thinking     string     // 可选：模型本步产生的思考摘要/推理文本（仅用于观测，不写入对话正文）
	ToolCalls    []ToolCall
	Usage        NormalizedUsage
	StopReason   StopReason
	ProviderMeta *ProviderMeta
}

// Provider 是所有模型适配器的统一接口。
// 任何新厂商或协议只需实现此接口，即可无缝接入 RunTurn 并支持会话中途热切换。
type Provider interface {
	// Name 返回协议/适配器名称（如 "openai_chat"、"openai_responses"、"anthropic"、"gemini"）。
	Name() string
	// Model 返回当前绑定的模型名称（如 "deepseek-chat"、"gpt-4.1"、"claude-sonnet-4-5"）。
	Model() string
	// Complete 执行一次无状态视角的大模型补全调用。
	Complete(ctx context.Context, req TurnRequest) (TurnResponse, error)
}
