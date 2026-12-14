package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// TurnResult 是单次 RunTurn 交还给外层循环的最终结构化结果。
type TurnResult struct {
	Answer         string
	Steps          int
	StoppedByGuard bool
	StopReason     string
	Usage          provider.NormalizedUsage
	Stats          GuardStats
	Compacted      bool
}

// RunTurn 执行单次用户提问的内层自主循环（Thin Loop + Thick Harness）。
// 核心数据流严格咬合 5 步：
//  1. 可选阈值自动压缩 -> 写入用户消息；
//  2. 调用 Provider.Complete -> 记录 Usage；
//  3. 若无 ToolCalls -> 结束返回最终文本；
//  4. 若有 ToolCalls -> LoopGuard 指纹分流 -> ExecuteParallel 无锁并发 -> 原序合并并强配对回填；
//  5. 检查 LoopGuard 步数/预算软阈值 -> 触发则摘掉 tools 执行 finishWithoutTools 收尾。
func (s *Session) RunTurn(ctx context.Context, userInput string) (TurnResult, error) {
	if strings.TrimSpace(userInput) == "" {
		return TurnResult{}, fmt.Errorf("user input must not be empty")
	}

	var result TurnResult

	// 1. 阈值自动上下文压缩（仅在上一轮输入水位触及阈值时触发，平时保持历史只增不减保 Prefix Cache）
	if s.shouldAutoCompact() {
		compRes, err := s.Compact(ctx)
		if err == nil && compRes.Compacted {
			result.Compacted = true
		}
	}

	if err := s.appendMessage(provider.NewUserMessage(userInput)); err != nil {
		return result, err
	}

	// 每次提问独占一个全新的 LoopGuard
	guard := NewLoopGuard(s.guardCfg)
	toolSpecs := s.registry.Specs()

	for {
		stepNo := guard.Stats().Steps + 1
		s.emit(TurnEvent{
			Kind:    "step_start",
			Step:    stepNo,
			Message: fmt.Sprintf("calling %s (%s)", s.provider.Name(), s.provider.Model()),
		})

		resp, err := s.provider.Complete(ctx, provider.TurnRequest{
			SystemPrompt: s.systemPrompt,
			Messages:     s.History(),
			Tools:        toolSpecs,
		})
		if err != nil {
			return result, fmt.Errorf("provider %s failed at step %d: %w", s.provider.Name(), stepNo, err)
		}

		guard.RecordStep(resp.Usage)
		if err := s.recordUsage(resp.Usage); err != nil {
			return result, err
		}
		if inTokens := resp.Usage.TotalInput(); inTokens > 0 {
			s.lastInputTokens = inTokens
		}

		if err := s.appendMessage(provider.NewAssistantMessage(resp)); err != nil {
			return result, err
		}

		// 模型不再请求工具调用，正常收口返回
		if len(resp.ToolCalls) == 0 {
			stats := guard.Stats()
			result.Answer = resp.Text
			result.Steps = stats.Steps
			result.Usage = stats.Usage
			result.Stats = stats
			s.emit(TurnEvent{Kind: "final", Step: stats.Steps, Message: "turn completed", Usage: &stats.Usage})
			return result, nil
		}

		// 分流：放行正常调用，拦截原地/乒乓重复调用并保留原 CallID 合成错误回包
		allowed, blocked := guard.PartitionCalls(resp.ToolCalls)
		s.emit(TurnEvent{
			Kind:    "tool_calls",
			Step:    stepNo,
			Message: fmt.Sprintf("requested=%d allowed=%d blocked=%d", len(resp.ToolCalls), len(allowed), len(blocked)),
		})
		if len(blocked) > 0 {
			s.emit(TurnEvent{
				Kind:    "tool_blocked",
				Step:    stepNo,
				Message: fmt.Sprintf("blocked %d repeated tool call(s)", len(blocked)),
			})
		}

		// 无锁并发执行已放行的工具，并按原 ToolCalls 顺序与拦截结果拼齐
		executed := ExecuteParallel(ctx, s.registry, allowed, s.toolTimeout)
		merged := MergeResultsInOrder(resp.ToolCalls, executed, blocked)

		// 铁律：无论下面是否触发熔断，必须先将本轮 N 个配对的 ToolResult 写入历史，防止下一轮请求报 HTTP 400
		if err := s.appendMessage(provider.NewToolResultsMessage(merged)); err != nil {
			return result, err
		}
		s.emit(TurnEvent{Kind: "tool_done", Step: stepNo, Message: fmt.Sprintf("completed %d tool result(s)", len(merged))})

		// 检查步数上限或加权预算软阈值；触及则摘掉 tools 进行无工具总结收尾
		if stop, reason := guard.ShouldStop(); stop {
			s.emit(TurnEvent{Kind: "guard_stop", Step: stepNo, Message: reason})
			return s.finishWithoutTools(ctx, guard, reason, result.Compacted)
		}
	}
}

// finishWithoutTools 在触发步数/预算熔断后，摘掉 tools 列表并附加一次性收尾系统提示，
// 强制模型基于已收集信息输出最终纯文本总结，同时不破坏 Session.History 的角色交替结构。
func (s *Session) finishWithoutTools(ctx context.Context, guard *LoopGuard, reason string, compacted bool) (TurnResult, error) {
	wrapPrompt := s.systemPrompt + "\n\n[SYSTEM NOTICE: " + reason +
		". Tools have been disabled for this final response. Synthesize the best possible final answer strictly from the information already gathered, and note any remaining gaps concisely.]"

	resp, err := s.provider.Complete(ctx, provider.TurnRequest{
		SystemPrompt: wrapPrompt,
		Messages:     s.History(),
		Tools:        nil, // 彻底摘除工具声明
	})
	if err != nil {
		return TurnResult{}, fmt.Errorf("finishWithoutTools failed (%s): %w", reason, err)
	}

	guard.RecordStep(resp.Usage)
	if err := s.recordUsage(resp.Usage); err != nil {
		return TurnResult{}, err
	}
	if inTokens := resp.Usage.TotalInput(); inTokens > 0 {
		s.lastInputTokens = inTokens
	}

	// 收尾响应只保留纯文本，不再携带任何 ToolCalls
	resp.ToolCalls = nil
	if err := s.appendMessage(provider.NewAssistantMessage(resp)); err != nil {
		return TurnResult{}, err
	}

	stats := guard.Stats()
	s.emit(TurnEvent{Kind: "final", Step: stats.Steps, Message: "finished without tools: " + reason, Usage: &stats.Usage})
	return TurnResult{
		Answer:         resp.Text,
		Steps:          stats.Steps,
		StoppedByGuard: true,
		StopReason:     reason,
		Usage:          stats.Usage,
		Stats:          stats,
		Compacted:      compacted,
	}, nil
}

func (s *Session) shouldAutoCompact() bool {
	if s.compactionCfg.MaxContextTokens <= 0 || s.lastInputTokens <= 0 {
		return false
	}
	threshold := int(float64(s.compactionCfg.MaxContextTokens) * s.compactionCfg.TriggerRatio)
	return s.lastInputTokens >= threshold
}
