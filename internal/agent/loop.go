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
	// Truncated 为 true 表示最终回答因单次输出上限（max_tokens）被截断，且自动续写次数已用尽。
	Truncated bool
}

// DefaultMaxContinuations 是输出被 max_tokens 截断时每次提问最多自动续写的次数。
const DefaultMaxContinuations = 2

// continuationPrompt 在输出被截断后追加为 user 消息，引导模型无缝续写（而不是重新开头）。
const continuationPrompt = "[SYSTEM NOTICE: your previous reply was cut off by the output token limit. " +
	"Continue exactly where it stopped, without repeating earlier text or adding a preamble. " +
	"If you were in the middle of a tool call, re-issue it with smaller arguments (e.g. split a large file write into several calls).]"

// RunTurn 执行单次用户提问的内层自主循环（Thin Loop + Thick Harness）。
// 核心数据流严格咬合 5 步：
//  1. 可选阈值自动压缩 -> 写入用户消息；
//  2. 调用 Provider.Complete -> 记录 Usage；
//  3. 若无 ToolCalls -> 结束返回最终文本；
//  4. 若有 ToolCalls -> LoopGuard 指纹分流 -> ExecuteParallel 无锁并发 -> 原序合并并强配对回填；
//  5. 检查 LoopGuard 步数/预算软阈值 -> 触发则禁用工具执行 finishWithoutTools 收尾。
//
// 输出被 max_tokens 截断时自动追加续写指令重试（每次提问至多 maxContinuations 次）。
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
	turnID := s.beginTurnTrace()

	// 1. 阈值自动上下文压缩（仅在上一轮输入水位触及阈值时触发，平时保持历史只增不减保 Prefix Cache）
	if s.shouldAutoCompact() {
		compRes, err := s.Compact(ctx)
		if err == nil && compRes.Compacted {
			result.Compacted = true
		}
	}

	// 首次写入失败发生在 LoopGuard 创建之前，步数与续写次数都是 0。
	if err := s.appendTaggedMessage(userMessage, messageTag{origin: OriginUser}); err != nil {
		return result, s.failTurn(turnID, turnStart, 0, result.Compacted, 0, err)
	}

	// 每次提问独占一个全新的 LoopGuard
	guard := NewLoopGuard(s.guardCfg)
	toolSpecs := s.registry.Specs()

	// 输出被 max_tokens 截断时的自动续写状态：answerPrefix 累积被截断的正文片段
	var answerPrefix strings.Builder
	continuations := 0

	for {
		stepNo := guard.Stats().Steps + 1
		resp, err := s.callModel(ctx, guard, stepNo, phaseLoop, fmt.Sprintf("calling %s (%s)", s.provider.Name(), s.provider.Model()), provider.TurnRequest{
			SystemPrompt: s.SystemPrompt(),
			Messages:     s.History(),
			Tools:        toolSpecs,
		})
		if err != nil {
			return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations,
				fmt.Errorf("provider %s failed at step %d: %w", s.provider.Name(), stepNo, err))
		}

		if err := s.appendMessage(provider.NewAssistantMessage(resp)); err != nil {
			return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations, err)
		}

		// 正文被 max_tokens 截断（截断的半截工具调用已在 Provider 层丢弃）：自动追加续写指令进入下一步，
		// 续写步仍保留工具能力，模型可据此重新发起被截断的工具调用。
		truncated := len(resp.ToolCalls) == 0 && resp.StopReason == provider.StopMaxTokens
		if truncated && continuations < s.maxContinuations {
			if stop, _ := guard.ShouldStop(); !stop {
				continuations++
				answerPrefix.WriteString(resp.Text)
				s.emit(TurnEvent{
					Kind:    "continue",
					Step:    stepNo,
					Message: fmt.Sprintf("output hit max_tokens, auto-continuing (%d/%d)", continuations, s.maxContinuations),
				})
				if err := s.appendTaggedMessage(provider.NewUserMessage(continuationPrompt), messageTag{
					origin:        OriginSynthetic,
					originSubtype: SubtypeContinuation,
				}); err != nil {
					return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations, err)
				}
				continue
			}
		}
		if len(resp.ToolCalls) > 0 {
			answerPrefix.Reset() // 中间过程的正文不属于最终回答
		}

		// 模型不再请求工具调用，正常收口返回
		if len(resp.ToolCalls) == 0 {
			stats := guard.Stats()
			result.Answer = answerPrefix.String() + resp.Text
			result.Truncated = truncated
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
			s.endTurnTrace(turnID, TurnTrace{
				Answer:        result.Answer,
				Steps:         stats.Steps,
				Truncated:     truncated,
				Compacted:     result.Compacted,
				DurationMs:    result.Duration.Milliseconds(),
				Continuations: continuations,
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
			_ = s.appendTaggedMessage(provider.NewToolResultsMessage(mergedCanceled), messageTag{
				toolResults: classifyToolResults(mergedCanceled, blockedSet, nil),
			})
			return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations,
				fmt.Errorf("approval interrupted at step %d: %w", stepNo, approveErr))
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
		if err := s.appendTaggedMessage(provider.NewToolResultsMessage(merged), messageTag{
			toolResults: classifyToolResults(merged, blockedSet, deniedSet),
		}); err != nil {
			return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations, err)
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

		// 检查步数上限或加权预算软阈值；触及则禁用工具进行无工具总结收尾
		if stop, reason := guard.ShouldStop(); stop {
			s.emit(TurnEvent{Kind: "guard_stop", Step: stepNo, Message: reason})
			return s.finishWithoutTools(ctx, guard, reason, result.Compacted, turnStart, turnID, continuations)
		}
	}
}

// phaseLoop 与 phaseFinish 标识单步模型调用发生在主循环还是熔断收尾阶段。
const (
	phaseLoop   = "loop"
	phaseFinish = "finish_without_tools"
)

// guardStopNoticeFmt 是熔断收尾时追加的一次性 user 指令。
// 以 user 消息而非改写 SystemPrompt 的方式注入：system + tools 前缀保持字节级不变，Prefix Cache 与
// Responses previous_response_id 续接都不会因收尾而失效。
const guardStopNoticeFmt = "[SYSTEM NOTICE: %s. Tool use is now disabled. " +
	"Write the final answer for the user in plain prose, strictly from the information already gathered, " +
	"and note any remaining gaps concisely. Do NOT emit any tool-call syntax or markup.]"

// finishWithoutTools 在触发步数/预算熔断后，禁用工具调用（保留工具声明 + tool_choice=none）并追加一次性收尾指令，
// 强制模型基于已收集信息输出最终纯文本总结；若总结被 max_tokens 截断，自动续写至多 maxContinuations 次。
//
// 为什么不直接摘掉 Tools：历史中已有大量工具调用，若本次请求不再声明工具，部分模型/网关（如 DeepSeek 的
// Anthropic 兼容端点）会把原生工具调用标记（DSML）当正文吐出，导致最终回答变成一堆无法执行的调用语法。
func (s *Session) finishWithoutTools(
	ctx context.Context,
	guard *LoopGuard,
	reason string,
	compacted bool,
	turnStart time.Time,
	turnID uint64,
	continuations int,
) (TurnResult, error) {
	// 收尾阶段任何提前返回都补写终态摘要，保证熔断轨迹不留缺口。
	fail := func(err error) (TurnResult, error) {
		s.endTurnTrace(turnID, TurnTrace{
			Steps:          guard.Stats().Steps,
			StoppedByGuard: true,
			StopReason:     reason,
			Compacted:      compacted,
			DurationMs:     time.Since(turnStart).Milliseconds(),
			Continuations:  continuations,
			Error:          errString(err),
		})
		return TurnResult{}, err
	}

	if err := s.appendTaggedMessage(provider.NewUserMessage(fmt.Sprintf(guardStopNoticeFmt, reason)), messageTag{
		origin:        OriginSynthetic,
		originSubtype: SubtypeGuardStop,
	}); err != nil {
		return fail(err)
	}
	toolSpecs := s.registry.Specs()

	var answer strings.Builder
	truncated := false
	for attempt := 0; ; attempt++ {
		stepNo := guard.Stats().Steps + 1
		label := fmt.Sprintf("synthesizing final answer without tools (%s)", s.provider.Model())
		if attempt > 0 {
			label = fmt.Sprintf("continuing truncated final answer (%s)", s.provider.Model())
		}
		resp, err := s.callModel(ctx, guard, stepNo, phaseFinish, label, provider.TurnRequest{
			SystemPrompt:   s.SystemPrompt(),
			Messages:       s.History(),
			Tools:          toolSpecs,
			DisableToolUse: true,
		})
		if err != nil {
			return fail(fmt.Errorf("finishWithoutTools failed (%s): %w", reason, err))
		}

		// 收尾响应只保留纯文本；即便网关无视 tool_choice=none 返回了工具调用也一律丢弃，避免悬挂未配对调用
		resp.ToolCalls = nil
		if err := s.appendMessage(provider.NewAssistantMessage(resp)); err != nil {
			return fail(err)
		}
		answer.WriteString(resp.Text)

		truncated = resp.StopReason == provider.StopMaxTokens
		if !truncated || attempt >= s.maxContinuations {
			break
		}
		s.emit(TurnEvent{
			Kind:    "continue",
			Step:    stepNo,
			Message: fmt.Sprintf("output hit max_tokens, auto-continuing (%d/%d)", attempt+1, s.maxContinuations),
		})
		if err := s.appendTaggedMessage(provider.NewUserMessage(continuationPrompt), messageTag{
			origin:        OriginSynthetic,
			originSubtype: SubtypeContinuation,
		}); err != nil {
			return fail(err)
		}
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
	s.endTurnTrace(turnID, TurnTrace{
		Answer:         answer.String(),
		Steps:          stats.Steps,
		StoppedByGuard: true,
		StopReason:     reason,
		Truncated:      truncated,
		Compacted:      compacted,
		DurationMs:     totalDur.Milliseconds(),
		Continuations:  continuations,
	})
	return TurnResult{
		Answer:         answer.String(),
		Steps:          stats.Steps,
		StoppedByGuard: true,
		StopReason:     reason,
		Usage:          stats.Usage,
		Stats:          stats,
		Compacted:      compacted,
		Duration:       totalDur,
		Truncated:      truncated,
	}, nil
}

// callModel 发起单步模型调用：发出 step_start/step_done 事件、注入流式回调与输出上限，并记账 Usage。
// 用量通过 EventStep 落盘（携带请求参数与 stop_reason），与 EventUsage 互斥，避免重放时重复记账。
func (s *Session) callModel(ctx context.Context, guard *LoopGuard, stepNo int, phase, label string, req provider.TurnRequest) (provider.TurnResponse, error) {
	stepStart := time.Now()
	p := s.provider
	s.emit(TurnEvent{
		Kind:     "step_start",
		Step:     stepNo,
		Provider: p.Name(),
		Model:    p.Model(),
		Message:  label,
	})

	req.OnDelta = s.onDelta
	req.MaxTokens = s.maxOutputTokens
	req.ThinkingLevel = s.ThinkingLevel()
	// 原生联网搜索：收尾总结（DisableToolUse）时不再搜索，避免熔断后继续产生搜索费用
	req.WebSearch = s.webSearch.Load() && !req.DisableToolUse
	resp, err := p.Complete(ctx, req)
	if err != nil {
		return provider.TurnResponse{}, err
	}

	guard.RecordStep(resp.Usage)
	s.mu.Lock()
	s.totalUsage = s.totalUsage.Add(resp.Usage)
	s.mu.Unlock()
	if inTokens := resp.Usage.TotalInput(); inTokens > 0 {
		s.lastInputTokens = inTokens
	}
	stepDur := time.Since(stepStart)
	if err := s.appendStepTrace(stepTrace(stepNo, phase, p, req, resp, guard.cfg.Weights, stepDur.Milliseconds())); err != nil {
		return provider.TurnResponse{}, err
	}
	stepUsage := resp.Usage
	s.emit(TurnEvent{
		Kind:     "step_done",
		Step:     stepNo,
		Provider: p.Name(),
		Model:    p.Model(),
		Usage:    &stepUsage,
		Duration: stepDur,
	})
	return resp, nil
}

func (s *Session) shouldAutoCompact() bool {
	if s.compactionCfg.MaxContextTokens <= 0 || s.lastInputTokens <= 0 {
		return false
	}
	threshold := int(float64(s.compactionCfg.MaxContextTokens) * s.compactionCfg.TriggerRatio)
	return s.lastInputTokens >= threshold
}
