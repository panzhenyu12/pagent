package agent

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
)

const (
	compactionAckText = "Understood. I have restored the conversation context from the summary and will continue from here."

	compactionSystemPrompt = `You are a technical conversation compactor. Summarize the earlier conversation history concisely in Markdown so an AI engineering agent can continue seamlessly without losing critical facts.
Preserve strictly:
1. User goals, requirements, and explicit constraints.
2. Confirmed facts: file paths, line numbers, symbols, config values, and artifact IDs.
3. Actions already performed: files written/edited, commands run, and key outputs/errors.
4. Open questions or remaining next steps.
Be dense, factual, and omit conversational filler.`
)

// CompactionConfig 控制阈值阶梯式上下文压缩行为。
// 平时保持历史只增不减以吃满 Prefix Cache；仅在输入 Token 触达阈值或手动 /compact 时一次性折叠前段历史。
type CompactionConfig struct {
	ModelWindows       map[string]int // exact provider:model or model name, configured by the owner
	MaxContextTokens   int            // 模型的上下文预算参考值（<=0 表示关闭自动压缩，仍可手动调用 Compact）
	TriggerRatio       float64        // 触发自动压缩的比例（默认 0.75）
	KeepRecentMessages int            // 压缩时尽量保留最近多少条完整消息（默认 8，覆盖两个完整 turn）
}

// DefaultCompactionConfig 返回默认压缩配置（默认关闭自动触发，由调用方按模型窗口显式开启；手动 /compact 始终可用）。
func DefaultCompactionConfig() CompactionConfig {
	return CompactionConfig{
		MaxContextTokens:   0,
		TriggerRatio:       0.75,
		KeepRecentMessages: 8,
	}
}

func (c CompactionConfig) withDefaults() CompactionConfig {
	if c.TriggerRatio <= 0 || c.TriggerRatio >= 1.0 {
		c.TriggerRatio = 0.75
	}
	if c.KeepRecentMessages <= 0 {
		c.KeepRecentMessages = 8
	}
	return c
}

// CompactionResult 描述一次压缩执行的结果。
type CompactionResult struct {
	Compacted    bool
	DroppedCount int
	Summary      string
	NewHistory   []provider.Message
	Usage        provider.NormalizedUsage
}

// findSafeSplitIndex 寻找合法的历史切分点：必须对齐到 RoleUser 边界（i > 0 且 history[i].Role == RoleUser），
// 绝不在 Assistant(tool_calls) 与 Tool(tool_results) 之间下刀，防止孤儿 tool_result 引发 HTTP 400。
func findSafeSplitIndex(history []provider.Message, keepRecent int) int {
	return safeTurnSplit(history, nil, keepRecent, 0)
}

func safeTurnSplit(history []provider.Message, origins []Origin, keepRecent, protect int) int {
	n := len(history)
	if n <= keepRecent+1 {
		return 0
	}
	boundary := func(i int) bool {
		return history[i].Role == provider.RoleUser && (i >= len(origins) || origins[i] == "" || origins[i] == OriginUser)
	}
	target := n - keepRecent
	if protect > 0 {
		for i := n - 1; i >= 0; i-- {
			if boundary(i) {
				protect--
				if protect == 0 {
					target = min(target, i)
					break
				}
			}
		}
		if protect > 0 {
			return 0
		}
		for i := target; i > 0; i-- {
			if boundary(i) {
				return i
			}
		}
		return 0 // never fall forward past the protected turn
	}
	for i := target; i > 0; i-- {
		if boundary(i) {
			return i
		}
	}
	for i := target + 1; i < n; i++ {
		if boundary(i) {
			return i
		}
	}
	return 0
}

// buildCompactedHistory 用一对 User + Assistant 承载摘要并拼接保留的尾部消息。
// 摘要对不绑定旧请求，保留的尾部消息也要从精简历史重建续接链。
func buildCompactedHistory(summary string, tail []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, 2+len(tail))
	out = append(out,
		provider.NewUserMessage("[Conversation Summary]\n"+strings.TrimSpace(summary)),
		provider.Message{
			Role:    provider.RoleAssistant,
			Content: compactionAckText,
		},
	)
	// A retained call may still point to the entire uncompressed server
	// history. Detach its chain on the copy, keeping reasoning and original logs.
	for _, msg := range tail {
		if meta := msg.ProviderMeta; meta != nil && meta.ResponseID != "" {
			local := *meta
			local.ResponseID = ""
			msg.ProviderMeta = &local
		}
		out = append(out, msg)
	}
	return out
}

// CompactHistory 使用当前 Provider 执行一次无工具（Tools: nil）摘要请求，将旧历史折叠为精简上下文。
func CompactHistory(ctx context.Context, p provider.Provider, history []provider.Message, keepRecent int) (CompactionResult, error) {
	if p == nil {
		return CompactionResult{}, fmt.Errorf("provider is nil")
	}
	if keepRecent <= 0 {
		keepRecent = 8
	}
	splitIdx := findSafeSplitIndex(history, keepRecent)
	res, err := compactAt(ctx, p, history, splitIdx, "", provider.TurnRequest{})
	if res.Compacted {
		res.NewHistory = buildCompactedHistory(res.Summary, history[splitIdx:])
	}
	return res, err
}

func compactAt(ctx context.Context, p provider.Provider, history []provider.Message, splitIdx int, directives string, req provider.TurnRequest) (CompactionResult, error) {
	if splitIdx <= 0 {
		return CompactionResult{Compacted: false, NewHistory: history}, nil
	}

	prompt := compactionSystemPrompt
	if directives != "" {
		prompt += "\nAlso preserve:\n" + directives
	}
	transcript := formatHistoryForCompaction(history[:splitIdx])
	req.SystemPrompt = prompt
	req.Messages = []provider.Message{provider.NewUserMessage("Please summarize the following earlier conversation turns:\n\n" + transcript)}
	req.DisableToolUse = true
	resp, err := p.Complete(ctx, req)
	failed := CompactionResult{Usage: resp.Usage}
	if err != nil {
		return failed, fmt.Errorf("compaction summary failed: %w", err)
	}
	summary := strings.TrimSpace(resp.Text)
	if resp.StopReason != "" && resp.StopReason != provider.StopEndTurn || len(resp.ToolCalls) > 0 || summary == "" {
		return failed, fmt.Errorf("compaction returned an incomplete summary")
	}

	return CompactionResult{
		Compacted:    true,
		DroppedCount: splitIdx,
		Summary:      summary,
		Usage:        resp.Usage,
	}, nil
}

// formatHistoryForCompaction 把待压缩的旧消息渲染为紧凑文本，并对超大单条工具结果做二次截断以防摘要请求本身爆窗。
func formatHistoryForCompaction(msgs []provider.Message) string {
	const maxToolSnippet = 1500
	var b strings.Builder
	for i, m := range msgs {
		fmt.Fprintf(&b, "[#%d %s]\n", i+1, m.Role)
		if m.Content != "" {
			b.WriteString(m.Content)
			b.WriteByte('\n')
		}
		for _, tc := range m.ToolCalls {
			fmt.Fprintf(&b, "-> tool_call %s(%s)\n", tc.Name, string(tc.Arguments))
		}
		for _, tr := range m.ToolResults {
			content := tr.Content
			if len(content) > maxToolSnippet {
				content = truncateHeadUTF8(content, maxToolSnippet) + "...[truncated for compaction]"
			}
			fmt.Fprintf(&b, "<- tool_result %s (is_error=%t): %s\n", tr.ToolName, tr.IsError, content)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func truncateHeadUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func truncateTailUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
