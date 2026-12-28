package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// TurnResult 是单次 RunTurn 交还给外层循环的最终结构化结果。
type TurnResult struct {
	FoldedTrace    []provider.Message `json:"-"` // local attribution only, never prompt material
	Interrupted    bool               // provider failure after completed, approved tool batches
	EvidenceReview string
	Skills         []skill.Use
	OutcomeCheck   *OutcomeCheck // local verification counters for an opt-in review
	Answer         string
	Steps          int
	DeniedCalls    int // Exclude permission denials from learning signals.
	StoppedByGuard bool
	StepLimited    bool // stop cause before any extra summary calls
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
	s.turnInput = userMessage.Content
	defer func() { s.turnInput = "" }()
	bounces := 0
	s.mu.Lock()
	s.turnSteps = s.turnSteps[:0]
	s.mu.Unlock()

	if s.shouldAutoCompact() {
		res, err := s.autoFold(ctx, -1, false)
		result.Compacted = res.Compacted
		if err != nil && ctx.Err() != nil {
			return result, s.failTurn(turnID, turnStart, 0, false, 0, err)
		}
	}

	// 首次写入失败发生在 LoopGuard 创建之前，步数与续写次数都是 0。
	if err := s.appendSkillUpdates(); err != nil {
		return result, s.failTurn(turnID, turnStart, 0, result.Compacted, 0, err)
	}
	var suggested []skill.Suggestion
	if err := s.suggest(userMessage.Content, "request", &suggested); err != nil {
		return result, s.failTurn(turnID, turnStart, 0, result.Compacted, 0, err)
	}
	var anchor string
	var progress progressReview
	if s.evidenceReviewMinTools > 0 {
		anchor = taskAnchor(turnStart)
		if err := s.appendTaggedMessage(provider.NewUserMessage(anchor), messageTag{origin: OriginHook, originSubtype: SubtypeBeforeModel}); err != nil {
			return result, s.failTurn(turnID, turnStart, 0, result.Compacted, 0, err)
		}
	}
	turnOffset := len(s.history)
	if err := s.appendTaggedMessage(userMessage, messageTag{origin: OriginUser}); err != nil {
		return result, s.failTurn(turnID, turnStart, 0, result.Compacted, 0, err)
	}

	// 每次提问独占一个全新的 LoopGuard
	guard := NewLoopGuard(s.guardCfg)
	toolSpecs := s.toolSpecs()
	gate := s.approvalGate

	// 输出被 max_tokens 截断时的自动续写状态：answerPrefix 累积被截断的正文片段
	var answerPrefix strings.Builder
	continuations := 0
	var retriedWindow, foldFailed bool
	canLearn := func() bool { return guard.Stats().BlockedCalls == 0 && result.DeniedCalls == 0 }
	// Keep local attribution and checks on the actual trajectory, even when
	// the provider sees a summary. Never put this trace back in its prompt.
	var earlier []provider.Message
	trajectory := func() []provider.Message {
		if len(earlier) == 0 {
			return s.History()[turnOffset:]
		}
		return append(earlier[:len(earlier):len(earlier)], s.history[turnOffset+1:]...)
	}
	fold := func() bool {
		before := s.history
		res, err := s.autoFold(ctx, turnOffset, canLearn())
		// Auxiliary summaries consume the optional spend budget, never a tool step.
		guard.weightedUsed += res.Usage.WeightedUnits(guard.cfg.Weights)
		foldFailed = err != nil
		if res.Compacted {
			if res.DroppedCount > turnOffset {
				start := turnOffset
				if len(earlier) > 0 {
					start++
				}
				earlier = append(earlier, before[start:res.DroppedCount]...)
			}
			result.Compacted = true
			turnOffset = latestInput(s.history, s.origins)
		}
		return res.Compacted
	}

	finish := func(reason string) (TurnResult, error) {
		s.emit(TurnEvent{Kind: "guard_stop", Step: guard.Stats().Steps, Message: reason})
		finished, err := s.finishWithoutTools(ctx, guard, reason, result.Compacted, turnStart, turnID, continuations, trajectory, suggested)
		finished.DeniedCalls = result.DeniedCalls
		if len(earlier) > 0 {
			finished.FoldedTrace = trajectory()
		}
		return finished, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations, err)
		}
		stepNo := guard.Stats().Steps + 1
		review := anchor != "" && progress.observations >= s.evidenceReviewMinTools && bounces == 0
		delta := s.onDelta
		if review && delta != nil {
			// Only a replaceable preview can receive provisional text.
			delta = func(d provider.StreamDelta) {
				if d.Kind != provider.DeltaText {
					s.onDelta(d)
				} else if s.onDraft != nil {
					s.onDraft(d.Text)
				}
			}
		}
		resp, err := s.callModel(ctx, guard, stepNo, phaseLoop, fmt.Sprintf("calling %s (%s)", s.provider.Name(), s.provider.Model()), provider.TurnRequest{
			SystemPrompt: s.SystemPrompt(),
			Messages:     s.History(),
			Tools:        toolSpecs,
			OnDelta:      delta,
		})
		if err != nil {
			var failed *completionError
			interrupted := errors.As(err, &failed) && ctx.Err() == nil && !errors.Is(err, context.Canceled)
			if interrupted && !retriedWindow && !foldFailed && s.compactionCfg.MaxContextTokens > 0 && contextRejected(err) && fold() {
				retriedWindow = true
				if stop, reason := guard.ShouldStop(); stop {
					return finish(reason)
				}
				continue
			}
			result.Interrupted = interrupted && ctx.Err() == nil && canLearn() && stepNo > 1
			return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations,
				fmt.Errorf("provider %s failed at step %d: %w", s.provider.Name(), stepNo, err))
		}
		retriedWindow = false

		var tag messageTag
		if s.checkDraft != nil && len(resp.ToolCalls) == 0 && resp.StopReason != provider.StopMaxTokens && answerPrefix.Len() == 0 {
			stop, _ := guard.ShouldStop()
			check, subtype := s.checkDraft(ctx, userMessage.Content, resp.Text, trajectory(), guard.cfg.MaxSteps-stepNo, bounces > 0, stop)
			if check.Verified || check.Calls > 0 {
				result.OutcomeCheck = &check
			}
			if check.Changed {
				resp.Text, resp.ProviderMeta = check.Answer, nil
				tag = messageTag{origin: OriginHook, originSubtype: subtype}
			}
		}
		if err := s.appendTaggedMessage(provider.NewAssistantMessage(resp), tag); err != nil {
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
			if review && s.onDelta != nil && resp.Text != "" {
				s.onDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: resp.Text})
			}
			answerPrefix.Reset() // 中间过程的正文不属于最终回答
		}

		// 模型不再请求工具调用，正常收口返回
		if len(resp.ToolCalls) == 0 {
			answer := answerPrefix.String() + resp.Text
			if stop, _ := guard.ShouldStop(); !stop && !truncated && tag.originSubtype == "" {
				note := s.reviewAnswer(ctx, stepNo, bounces, answer)
				if s.reviewAdvice != nil {
					note = s.reviewAdvice(userMessage.Content, answer, note, trajectory(), guard.cfg.MaxSteps-stepNo, bounces)
				}
				if note != "" && len(note) <= 4096 {
					if err := s.appendTaggedMessage(provider.NewUserMessage(note), messageTag{origin: OriginHook, originSubtype: SubtypeBeforeComplete}); err != nil {
						return result, s.failTurn(turnID, turnStart, stepNo, result.Compacted, continuations, err)
					}
					bounces++
					if s.selfReview {
						// Restrict the retry even if the initial turn allowed writes.
						// The local gate never changes permissions on a later turn.
						gate = NewApprovalGate(nil, nil, nil, "", ModeReadOnly)
						readable := make([]provider.ToolSpec, 0, len(toolSpecs))
						for _, spec := range toolSpecs {
							if def, ok := s.registry.Get(spec.Name); ok && !def.EffectiveRisk().RequiresApproval() {
								readable = append(readable, spec)
							}
						}
						toolSpecs = readable
					}
					answerPrefix.Reset()
					continue
				}
			}
			if review {
				if stop, _ := guard.ShouldStop(); !stop && !truncated && answer != "" {
					answer, result.EvidenceReview, err = s.reviewEvidence(ctx, guard, anchor, answer, toolSpecs)
					if err != nil {
						return result, s.failTurn(turnID, turnStart, guard.Stats().Steps, result.Compacted, continuations, err)
					}
				}
				if s.onDelta != nil {
					s.onDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: answer})
				}
			}
			stats := guard.Stats()
			result.Answer = answer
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
			if s.recall != nil || len(earlier) > 0 {
				trace := trajectory()
				if s.recall != nil {
					result.Skills = collectSkillActivity(trace, suggested, s.nativeCitationField)
				}
				if len(earlier) > 0 {
					result.FoldedTrace = trace
				}
			}
			s.endTurnTrace(turnID, TurnTrace{
				EvidenceReview: result.EvidenceReview,
				Skills:         result.Skills,
				Answer:         result.Answer,
				OutcomeCheck:   result.OutcomeCheck,
				Steps:          stats.Steps,
				Truncated:      truncated,
				Compacted:      result.Compacted,
				DurationMs:     result.Duration.Milliseconds(),
				Continuations:  continuations,
			})
			return result, nil
		}

		// 1) 死循环护栏分流：放行正常调用，拦截原地/乒乓重复调用并保留原 CallID 合成错误回包
		actions := resp.ToolCalls
		if s.recall != nil {
			actions = append([]provider.ToolCall(nil), actions...)
			for i, c := range actions {
				if !s.nativeCitationField(c.Name) {
					actions[i].Arguments = withoutCitation(c.Name, c.Arguments)
				}
			}
		}
		allowed, blocked := guard.PartitionCalls(actions)
		blockedSet := make(map[string]struct{}, len(blocked))
		for _, b := range blocked {
			blockedSet[b.CallID] = struct{}{}
		}

		// 2) HITL 人工/AI 审批门禁：对需要确认的工具按当前模式（ask/auto/yolo/readonly）审批；
		//    若等待审批期间被取消，先补齐配对的 canceled ToolResult 写入历史，确保同一会话下一轮提问不会触发 HTTP 400。
		approved, denied, outcomes, approveErr := gate.ApproveCalls(ctx, stepNo, userMessage.Content, s.registry, allowed)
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
			result.DeniedCalls += len(denied)
			s.emit(TurnEvent{
				Kind:    "tool_denied",
				Step:    stepNo,
				Message: fmt.Sprintf("user denied %d tool call(s)", len(denied)),
			})
		}

		// 3) 无锁并发执行已放行的工具，并按原 ToolCalls 顺序与拦截/拒绝结果拼齐
		toolStart := time.Now()
		executed := executeParallel(ctx, s.registry, approved, s.toolTimeout, s.postProcess, func(tr provider.ToolResult) {
			s.emit(TurnEvent{Kind: "tool_progress", Step: stepNo, Tools: []ToolEventItem{{
				CallID: tr.CallID, Name: tr.ToolName, IsError: tr.IsError, Output: tr.Content,
			}}})
		})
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

		// Look for a more specific symptom when a tool fails.
		if stop, _ := guard.ShouldStop(); s.recall != nil && !stop && len(suggested) < 2 {
			for _, tr := range executed {
				if tr.ToolName == "read_skill" || tr.ToolName == "read_case" || tr.ToolName == "search_skills" || tr.ToolName == "read_artifact" {
					continue
				}
				if !tool.Successful(tr) {
					if err := s.suggest(tr.Content[:min(len(tr.Content), 1024)], "tool_error", &suggested); err != nil {
						return result, s.failTurn(turnID, turnStart, stepNo, result.Compacted, continuations, err)
					}
					break
				}
			}
		}
		// Finish an exhausted turn before folding away its last observations.
		// Only a live, fully paired batch may trigger background learning.
		if ctx.Err() != nil {
			return result, s.failTurn(turnID, turnStart, stepNo, result.Compacted, continuations, ctx.Err())
		}
		if stop, reason := guard.ShouldStop(); stop {
			return finish(reason)
		}
		if !foldFailed && s.shouldAutoCompact() {
			fold()
			if err := ctx.Err(); err != nil {
				return result, s.failTurn(turnID, turnStart, stepNo, result.Compacted, continuations, err)
			}
			if stop, reason := guard.ShouldStop(); stop {
				return finish(reason)
			}
		}
		// Append only after all results are paired and any fold has finished.
		if note := progress.afterBatch(s.progressReviewAfterTools, executed, len(denied)+len(blocked) > 0); note != "" {
			if err := s.appendTaggedMessage(provider.NewUserMessage(note), messageTag{origin: OriginHook, originSubtype: SubtypeProgressReview}); err != nil {
				return result, s.failTurn(turnID, turnStart, stepNo, result.Compacted, continuations, err)
			}
		}
	}
}

// phaseLoop 与 phaseFinish 标识单步模型调用发生在主循环还是熔断收尾阶段。
const (
	phaseLoop   = "loop"
	phaseFinish = "finish_without_tools"

	// guardStopNoticeFmt 是熔断收尾时临时追加给模型的一次性 user 指令。
	// 关键不变量：该消息仅附加在本次收尾请求的 req.Messages 末尾，绝不写入 s.history 或 JSONL，
	// 既保持 system + tools + 历史前缀不变（Prefix Cache 命中）、让模型明确输出纯文本总结，
	// 又彻底避免残留指令污染后续轮次的工具调用能力。
	guardStopNoticeFmt = "[SYSTEM NOTICE: %s. Tool execution is paused for this final summary step. " +
		"Do NOT call any tools or emit any tool-call/DSML markup. " +
		"Write a clear, structured final answer for the user based strictly on the evidence already gathered so far, " +
		"and briefly note any remaining open questions or next steps.]"

	guardPlainSummarySystemPrompt = "You are a helpful engineering assistant summarizing work already performed. " +
		"Tool use is unavailable. Respond ONLY in clear, structured plain text/Markdown for the user. " +
		"Never output tool-call syntax or DSML markup."

	maxGuardSummaryTranscriptBytes = 80_000
)

// finishWithoutTools 在触发步数/预算熔断后收口：
//  1. 保留工具声明 + tool_choice=none，并在本次请求的 Messages 末尾附加瞬态收尾指令（不进 history/JSONL），
//     让模型基于已收集信息输出最终纯文本总结；
//  2. 流式与结果双层过滤 DSML 标记（防部分 DeepSeek 中转网关无视 tool_choice=none 把原始工具调用当正文吐出）；
//  3. 若清洗 DSML 后未剩有效正文，自动降级重试 1 次无 Tools 纯文本摘要请求，确保由 AI 产出真实总结；
//  4. 仅在重试仍无有效文本时，由代码输出明确兜底说明，绝不留空或落盘 DSML。
func (s *Session) finishWithoutTools(
	ctx context.Context,
	guard *LoopGuard,
	reason string,
	compacted bool,
	turnStart time.Time,
	turnID uint64,
	continuations int,
	trajectory func() []provider.Message,
	suggested []skill.Suggestion,
) (TurnResult, error) {
	stepLimited := guard.stepLimited()
	// 收尾阶段任何提前返回都补写终态摘要，保证熔断轨迹不留缺口。
	fail := func(err error) (TurnResult, error) {
		s.endTurnTrace(turnID, TurnTrace{
			Steps:          guard.Stats().Steps,
			StoppedByGuard: true,
			StepLimited:    stepLimited,
			StopReason:     reason,
			Compacted:      compacted,
			DurationMs:     time.Since(turnStart).Milliseconds(),
			Continuations:  continuations,
			Error:          errString(err),
		})
		return TurnResult{}, err
	}

	toolSpecs := s.toolSpecs()
	ephemeralNotice := provider.NewUserMessage(fmt.Sprintf(guardStopNoticeFmt, reason))

	var answer strings.Builder
	truncated := false
	for attempt := 0; ; attempt++ {
		stepNo := guard.Stats().Steps + 1
		label := fmt.Sprintf("synthesizing final answer without tools (%s)", s.provider.Model())
		if attempt > 0 {
			label = fmt.Sprintf("continuing truncated final answer (%s)", s.provider.Model())
		}

		reqMsgs := s.History()
		if attempt == 0 {
			reqMsgs = append(reqMsgs, ephemeralNotice)
		}

		filter := newDSMLDeltaFilter(s.onDelta)
		resp, err := s.callModel(ctx, guard, stepNo, phaseFinish, label, provider.TurnRequest{
			SystemPrompt:   s.SystemPrompt(),
			Messages:       reqMsgs,
			Tools:          toolSpecs,
			DisableToolUse: true,
			OnDelta:        filter.OnDelta,
		})
		filter.Flush()
		if err != nil && !(attempt == 0 && ctx.Err() == nil && s.compactionCfg.MaxContextTokens > 0 && contextRejected(err)) {
			return fail(fmt.Errorf("finishWithoutTools failed (%s): %w", reason, err))
		}

		// 收尾响应只保留纯文本；即便网关无视 tool_choice=none 返回了工具调用或 DSML 标记也一律清除。
		resp.ToolCalls = nil
		cleaned, _ := stripDSMLMarkup(resp.Text)
		resp.Text = cleaned

		// 若首轮收尾仅吐出 DSML / 空正文（或被清空的工具调用），不敷衍报错，
		// 而是自动降级为 1 次无 Tools、无 RoleTool 的纯文本总结请求，让 AI 真正总结已查到的进展。
		if attempt == 0 && strings.TrimSpace(resp.Text) == "" {
			retryStep := guard.Stats().Steps + 1
			retryFilter := newDSMLDeltaFilter(s.onDelta)
			retryResp, retryErr := s.callModel(ctx, guard, retryStep, phaseFinish,
				fmt.Sprintf("retrying plain-text final summary (%s)", s.provider.Model()),
				provider.TurnRequest{
					SystemPrompt:   guardPlainSummarySystemPrompt,
					Messages:       []provider.Message{provider.NewUserMessage(formatGuardPlainSummaryPrompt(s.History(), s.origins, reason))},
					Tools:          nil,
					DisableToolUse: true,
					OnDelta:        retryFilter.OnDelta,
				},
			)
			retryFilter.Flush()
			if retryErr != nil && err != nil {
				return fail(fmt.Errorf("final summary after context rejection: %w", retryErr))
			}
			if retryErr == nil {
				retryClean, _ := stripDSMLMarkup(retryResp.Text)
				if strings.TrimSpace(retryClean) != "" {
					retryResp.ToolCalls = nil
					retryResp.Text = retryClean
					resp = retryResp
				}
			}
		}

		if attempt == 0 && strings.TrimSpace(resp.Text) == "" {
			fallback := fmt.Sprintf("已触发护栏熔断（%s），模型在收尾阶段未能输出有效文字总结；已收集的上下文仍保留在当前会话中，你可以直接发送「总结已有进展」继续。", reason)
			resp.Text = fallback
			if s.onDelta != nil {
				s.onDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: fallback})
			}
		}

		var tag messageTag
		if s.checkDraft != nil && attempt == 0 && resp.StopReason != provider.StopMaxTokens {
			check, subtype := s.checkDraft(ctx, s.turnInput, resp.Text, trajectory(), 0, false, true)
			if check.Changed {
				resp.Text, resp.ProviderMeta = check.Answer, nil
				tag = messageTag{origin: OriginHook, originSubtype: subtype}
			}
		}
		if err := s.appendTaggedMessage(provider.NewAssistantMessage(resp), tag); err != nil {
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
	var uses []skill.Use
	if s.recall != nil {
		uses = collectSkillActivity(trajectory(), suggested, s.nativeCitationField)
	}
	s.endTurnTrace(turnID, TurnTrace{
		Skills:         uses,
		Answer:         answer.String(),
		Steps:          stats.Steps,
		StoppedByGuard: true,
		StepLimited:    stepLimited,
		StopReason:     reason,
		Truncated:      truncated,
		Compacted:      compacted,
		DurationMs:     totalDur.Milliseconds(),
		Continuations:  continuations,
	})
	return TurnResult{
		Skills:         uses,
		Answer:         answer.String(),
		Steps:          stats.Steps,
		StoppedByGuard: true,
		StepLimited:    stepLimited,
		StopReason:     reason,
		Usage:          stats.Usage,
		Stats:          stats,
		Compacted:      compacted,
		Duration:       totalDur,
		Truncated:      truncated,
	}, nil
}

// formatGuardPlainSummaryPrompt renders the current canonical history as a bounded
// plain-text transcript (no tool_calls / role:tool messages) for the fallback
// plain-text summary retry when a gateway ignores tool_choice=none and emits DSML.
func formatGuardPlainSummaryPrompt(history []provider.Message, origins []Origin, reason string) string {
	transcript := formatHistoryForCompaction(history, origins)
	if len(transcript) > maxGuardSummaryTranscriptBytes {
		// Keep the opening user request + the most recent findings within budget.
		headBudget := 8_000
		tailBudget := maxGuardSummaryTranscriptBytes - headBudget - 128
		head := truncateHeadUTF8(transcript, headBudget)
		tail := truncateTailUTF8(transcript, tailBudget)
		transcript = head + "\n\n...(middle steps omitted for summary budget)...\n\n" + tail
	}
	return fmt.Sprintf(
		"Work stopped at a configured limit (%s). "+
			"Based ONLY on the conversation transcript below, write a clear, structured final summary in the user's language covering:\n"+
			"1. Supported findings and their evidence.\n"+
			"2. Actions already taken or verified.\n"+
			"3. Remaining open questions or recommended next steps.\n"+
			"Do NOT call any tools or emit any tool-call/DSML markup.\n\n"+
			"--- Transcript ---\n%s",
		reason, transcript,
	)
}

type completionError struct{ error }

func (e *completionError) Unwrap() error { return e.error }

// callModel 发起单步模型调用：发出 step_start/step_done 事件、注入流式回调与输出上限，并记账 Usage。
// 用量通过 EventStep 落盘（携带请求参数与 stop_reason），与 EventUsage 互斥，避免重放时重复记账。
func (s *Session) callModel(ctx context.Context, guard *LoopGuard, stepNo int, phase, label string, req provider.TurnRequest) (provider.TurnResponse, error) {
	if err := s.beforeModel(ctx, stepNo, &req); err != nil {
		return provider.TurnResponse{}, err
	}
	stepStart := time.Now()
	p := s.provider
	s.emit(TurnEvent{
		Kind:     "step_start",
		Step:     stepNo,
		Provider: p.Name(),
		Model:    p.Model(),
		Message:  label,
	})

	if req.OnDelta == nil && phase != phaseEvidenceReview {
		req.OnDelta = s.onDelta
	}
	req.MaxTokens = s.maxOutputTokens
	req.ThinkingLevel = s.ThinkingLevel()
	req.Temperature = s.temperature
	// 原生联网搜索：收尾总结（DisableToolUse）时不再搜索，避免熔断后继续产生搜索费用
	req.WebSearch = s.webSearch.Load() && !req.DisableToolUse
	resp, err := p.Complete(ctx, req)
	if err != nil {
		if phase == phaseEvidenceReview && ctx.Err() == nil {
			s.emit(TurnEvent{Kind: "step_done", Step: stepNo, Message: "evidence review unavailable"})
			return provider.TurnResponse{}, nil
		}
		return provider.TurnResponse{}, &completionError{err}
	}

	guard.RecordStep(resp.Usage)
	s.mu.Lock()
	s.totalUsage = s.totalUsage.Add(resp.Usage)
	s.turnSteps = append(s.turnSteps, resp.Usage)
	if inTokens := resp.Usage.TotalInput(); inTokens > 0 {
		s.lastInputTokens = inTokens
	}
	s.mu.Unlock()
	stepDur := time.Since(stepStart)
	trace := stepTrace(stepNo, phase, p, req, resp, guard.cfg.Weights, stepDur.Milliseconds())
	if s.store != nil && s.store.trial {
		specs, err := json.Marshal(req.Tools)
		if err != nil {
			return provider.TurnResponse{}, err
		}
		trace.SystemSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(req.SystemPrompt)))
		trace.ToolsSHA256 = fmt.Sprintf("%x", sha256.Sum256(specs))
	}
	if err := s.appendStepTrace(trace); err != nil {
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shouldAutoCompactLocked()
}

func (s *Session) shouldAutoCompactLocked() bool {
	if s.compactionCfg.MaxContextTokens <= 0 || s.lastInputTokens <= 0 {
		return false
	}
	limit := s.compactionCfg.MaxContextTokens
	windows := s.compactionCfg.ModelWindows
	override := windows[s.provider.Name()+":"+s.provider.Model()]
	if override == 0 {
		override = windows[s.provider.Model()]
	}
	if override > 0 {
		limit = min(limit, override)
	}
	threshold := int(float64(limit) * s.compactionCfg.TriggerRatio)
	return s.lastInputTokens >= threshold
}
