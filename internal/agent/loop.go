package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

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
	Duration       time.Duration
}

// RunTurn 执行单次用户提问的内层自主循环（Thin Loop + Thick Harness）。
// 核心数据流严格咬合 5 步：
//  1. 可选阈值自动压缩 -> 写入用户消息；
//  2. 调用 Provider.Complete -> 记录 Usage；
//  3. 若无 ToolCalls -> 结束返回最终文本；
//  4. 若有 ToolCalls -> LoopGuard 指纹分流 -> ExecuteParallel 无锁并发 -> 原序合并并强配对回填；
//  5. 检查 LoopGuard 步数/预算软阈值 -> 触发则摘掉 tools 执行 finishWithoutTools 收尾。
func (s *Session) RunTurn(ctx context.Context, userInput string) (TurnResult, error) {
	return s.runTurnMessage(ctx, provider.NewUserMessage(userInput))
}

// RunTurnWithAttachments sends a user turn containing bounded multimodal data.
func (s *Session) RunTurnWithAttachments(ctx context.Context, msg provider.Message) (TurnResult, error) {
	if msg.Role != provider.RoleUser || strings.TrimSpace(msg.Content) == "" && len(msg.Images) == 0 && len(msg.Attachments) == 0 {
		return TurnResult{}, fmt.Errorf("user message must contain text or attachment")
	}
	return s.runTurnMessage(ctx, msg)
}

func (s *Session) runTurnMessage(ctx context.Context, userMessage provider.Message) (TurnResult, error) {
	if strings.TrimSpace(userMessage.Content) == "" && len(userMessage.Images) == 0 && len(userMessage.Attachments) == 0 {
		return TurnResult{}, fmt.Errorf("user input must not be empty")
	}

	var result TurnResult
	turnStart := time.Now()

	// 1. 阈值自动上下文压缩（仅在上一轮输入水位触及阈值时触发，平时保持历史只增不减保 Prefix Cache）
	if s.shouldAutoCompact() {
		compRes, err := s.Compact(ctx)
		if err == nil && compRes.Compacted {
			result.Compacted = true
		}
	}

	if err := s.appendMessage(userMessage); err != nil {
		return result, err
	}

	// 每次提问独占一个全新的 LoopGuard
	guard := NewLoopGuard(s.guardCfg)
	toolSpecs := s.registry.Specs()

	for {
		stepNo := guard.Stats().Steps + 1
		stepStart := time.Now()
		s.emit(TurnEvent{
			Kind:     "step_start",
			Step:     stepNo,
			Provider: s.provider.Name(),
			Model:    s.provider.Model(),
			Message:  fmt.Sprintf("calling %s (%s)", s.provider.Name(), s.provider.Model()),
		})

		resp, err := s.provider.Complete(ctx, provider.TurnRequest{
			SystemPrompt: s.systemPrompt,
			Messages:     s.History(),
			Tools:        toolSpecs,
			OnDelta:      s.onDelta,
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

		stepUsage := resp.Usage
		s.emit(TurnEvent{
			Kind:     "step_done",
			Step:     stepNo,
			Provider: s.provider.Name(),
			Model:    s.provider.Model(),
			Usage:    &stepUsage,
			Duration: time.Since(stepStart),
		})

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
			result.Duration = time.Since(turnStart)
			s.emit(TurnEvent{
				Kind:     "final",
				Step:     stats.Steps,
				Provider: s.provider.Name(),
				Model:    s.provider.Model(),
				Message:  "turn completed",
				Usage:    &stats.Usage,
				Duration: result.Duration,
			})
			return result, nil
		}

		// 1) 死循环护栏分流：放行正常调用，拦截原地/乒乓重复调用并保留原 CallID 合成错误回包
		allowed, blocked := guard.PartitionCalls(resp.ToolCalls)
		blockedSet := make(map[string]struct{}, len(blocked))
		for _, b := range blocked {
			blockedSet[b.CallID] = struct{}{}
		}

		// 2) HITL 人工/AI 审批门禁：对需要确认的工具按当前模式（ask/auto/yolo/readonly）审批；
		//    若等待审批期间被取消，先补齐配对的 canceled ToolResult 写入历史，确保同一会话下一轮提问不会触发 HTTP 400。
		approved, denied, outcomes, approveErr := s.approvalGate.ApproveCalls(ctx, stepNo, userMessage.Content, s.registry, allowed)
		if approveErr != nil {
			canceledResults := make([]provider.ToolResult, 0, len(allowed))
			for _, tc := range allowed {
				canceledResults = append(canceledResults, provider.ToolResult{
					CallID:   tc.ID,
					ToolName: tc.Name,
					Content:  formatToolError("canceled", "turn canceled while awaiting user approval", false, ""),
					IsError:  true,
				})
			}
			mergedCanceled := MergeResultsInOrder(resp.ToolCalls, canceledResults, blocked)
			_ = s.appendMessage(provider.NewToolResultsMessage(mergedCanceled))
			return result, fmt.Errorf("approval interrupted at step %d: %w", stepNo, approveErr)
		}
		for _, oc := range outcomes {
			if oc.AIApproved {
				msg := fmt.Sprintf("🤖 AI auto-approved %s", oc.Summary)
				if oc.Reason != "" {
					msg += " — " + oc.Reason
				}
				s.emit(TurnEvent{Kind: "tool_approved", Step: stepNo, Message: msg})
			}
		}

		deniedSet := make(map[string]struct{}, len(denied))
		for _, d := range denied {
			deniedSet[d.CallID] = struct{}{}
		}

		reqItems := make([]ToolEventItem, 0, len(resp.ToolCalls))
		for _, tc := range resp.ToolCalls {
			_, isBlocked := blockedSet[tc.ID]
			_, isDenied := deniedSet[tc.ID]
			reqItems = append(reqItems, ToolEventItem{
				CallID:  tc.ID,
				Name:    tc.Name,
				Args:    string(tc.Arguments),
				Blocked: isBlocked,
				Denied:  isDenied,
			})
		}
		s.emit(TurnEvent{
			Kind:    "tool_calls",
			Step:    stepNo,
			Message: fmt.Sprintf("requested=%d approved=%d denied=%d blocked=%d", len(resp.ToolCalls), len(approved), len(denied), len(blocked)),
			Tools:   reqItems,
		})
		if len(blocked) > 0 {
			s.emit(TurnEvent{
				Kind:    "tool_blocked",
				Step:    stepNo,
				Message: fmt.Sprintf("blocked %d repeated tool call(s)", len(blocked)),
			})
		}
		if len(denied) > 0 {
			s.emit(TurnEvent{
				Kind:    "tool_denied",
				Step:    stepNo,
				Message: fmt.Sprintf("user denied %d tool call(s)", len(denied)),
			})
		}

		// 3) 无锁并发执行已放行的工具，并按原 ToolCalls 顺序与拦截/拒绝结果拼齐
		toolStart := time.Now()
		executed := ExecuteParallel(ctx, s.registry, approved, s.toolTimeout)
		rejected := make([]provider.ToolResult, 0, len(blocked)+len(denied))
		rejected = append(rejected, blocked...)
		rejected = append(rejected, denied...)
		merged := MergeResultsInOrder(resp.ToolCalls, executed, rejected)
		toolElapsed := time.Since(toolStart)

		// 铁律：无论下面是否触发熔断，必须先将本轮 N 个配对的 ToolResult 写入历史，防止下一轮请求报 HTTP 400
		if err := s.appendMessage(provider.NewToolResultsMessage(merged)); err != nil {
			return result, err
		}
		doneItems := make([]ToolEventItem, 0, len(merged))
		for i, tr := range merged {
			_, isBlocked := blockedSet[tr.CallID]
			_, isDenied := deniedSet[tr.CallID]
			args := ""
			if i < len(resp.ToolCalls) {
				args = string(resp.ToolCalls[i].Arguments)
			}
			doneItems = append(doneItems, ToolEventItem{
				CallID:  tr.CallID,
				Name:    tr.ToolName,
				Args:    args,
				IsError: tr.IsError,
				Blocked: isBlocked,
				Denied:  isDenied,
				Output:  tr.Content,
			})
		}
		s.emit(TurnEvent{
			Kind:     "tool_done",
			Step:     stepNo,
			Message:  fmt.Sprintf("completed %d tool result(s)", len(merged)),
			Duration: toolElapsed,
			Tools:    doneItems,
		})

		// 检查步数上限或加权预算软阈值；触及则摘掉 tools 进行无工具总结收尾
		if stop, reason := guard.ShouldStop(); stop {
			s.emit(TurnEvent{Kind: "guard_stop", Step: stepNo, Message: reason})
			return s.finishWithoutTools(ctx, guard, reason, result.Compacted, turnStart)
		}
	}
}

// finishWithoutTools 在触发步数/预算熔断后，摘掉 tools 列表并附加一次性收尾系统提示，
// 强制模型基于已收集信息输出最终纯文本总结，同时不破坏 Session.History 的角色交替结构。
func (s *Session) finishWithoutTools(ctx context.Context, guard *LoopGuard, reason string, compacted bool, turnStart time.Time) (TurnResult, error) {
	wrapPrompt := s.systemPrompt + "\n\n[SYSTEM NOTICE: " + reason +
		". Tools have been disabled for this final response. Synthesize the best possible final answer strictly from the information already gathered, and note any remaining gaps concisely.]"

	stepNo := guard.Stats().Steps + 1
	stepStart := time.Now()
	s.emit(TurnEvent{
		Kind:     "step_start",
		Step:     stepNo,
		Provider: s.provider.Name(),
		Model:    s.provider.Model(),
		Message:  fmt.Sprintf("synthesizing final answer without tools (%s)", s.provider.Model()),
	})

	resp, err := s.provider.Complete(ctx, provider.TurnRequest{
		SystemPrompt: wrapPrompt,
		Messages:     s.History(),
		Tools:        nil, // 彻底摘除工具声明
		OnDelta:      s.onDelta,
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
	stepUsage := resp.Usage
	s.emit(TurnEvent{
		Kind:     "step_done",
		Step:     stepNo,
		Provider: s.provider.Name(),
		Model:    s.provider.Model(),
		Usage:    &stepUsage,
		Duration: time.Since(stepStart),
	})

	// 收尾响应只保留纯文本，不再携带任何 ToolCalls
	resp.ToolCalls = nil
	if err := s.appendMessage(provider.NewAssistantMessage(resp)); err != nil {
		return TurnResult{}, err
	}

	stats := guard.Stats()
	totalDur := time.Since(turnStart)
	s.emit(TurnEvent{
		Kind:     "final",
		Step:     stats.Steps,
		Provider: s.provider.Name(),
		Model:    s.provider.Model(),
		Message:  "finished without tools: " + reason,
		Usage:    &stats.Usage,
		Duration: totalDur,
	})
	return TurnResult{
		Answer:         resp.Text,
		Steps:          stats.Steps,
		StoppedByGuard: true,
		StopReason:     reason,
		Usage:          stats.Usage,
		Stats:          stats,
		Compacted:      compacted,
		Duration:       totalDur,
	}, nil
}

func (s *Session) shouldAutoCompact() bool {
	if s.compactionCfg.MaxContextTokens <= 0 || s.lastInputTokens <= 0 {
		return false
	}
	threshold := int(float64(s.compactionCfg.MaxContextTokens) * s.compactionCfg.TriggerRatio)
	return s.lastInputTokens >= threshold
}
