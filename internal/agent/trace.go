package agent

import (
	"encoding/json"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// classifyToolResults 为一条 RoleTool 消息里的每个 ToolResult 生成旁路处置标注。
// 判定只读取已有结果内容，不改动任何审批/护栏逻辑：
//   - 在 blocked 集合中        -> LoopGuard 指纹拦截；
//   - 在 denied 集合中         -> 按审批层写入的 error 码区分人工拒绝 / AI 拒绝 / readonly 拒绝，并提取拒绝理由；
//   - 其余                     -> 正常执行（工具自身报错仍记为 executed，是否成功看 ToolResult.IsError）。
func classifyToolResults(merged []provider.ToolResult, blocked, denied map[string]struct{}) []TraceToolResult {
	out := make([]TraceToolResult, 0, len(merged))
	for _, tr := range merged {
		item := TraceToolResult{CallID: tr.CallID, Outcome: ToolResultExecuted}
		switch {
		case hasKey(blocked, tr.CallID):
			item.Outcome = ToolResultBlocked
		case hasKey(denied, tr.CallID):
			item.Outcome, item.Reason = classifyDeniedResult(tr.Content)
		default:
			if code, _ := toolErrorCode(tr.Content); code == "canceled" {
				item.Outcome = ToolResultCanceled
			}
		}
		out = append(out, item)
	}
	return out
}

func classifyDeniedResult(content string) (ToolResultOrigin, string) {
	var payload struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(content), &payload)
	switch payload.Error {
	case "ai_reviewer_denied":
		return ToolResultDeniedAI, payload.Reason
	case "read_only_mode":
		return ToolResultDeniedReadOnly, payload.Reason
	default:
		return ToolResultDeniedUser, payload.Reason
	}
}

func toolErrorCode(content string) (string, bool) {
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil || payload.Error == "" {
		return "", false
	}
	return payload.Error, true
}

func hasKey(m map[string]struct{}, k string) bool {
	if m == nil {
		return false
	}
	_, ok := m[k]
	return ok
}

// toolNamesOf 提取有序工具名列表（按注册顺序，Prefix Cache 漂移诊断用）。
func toolNamesOf(specs []provider.ToolSpec) []string {
	if len(specs) == 0 {
		return nil
	}
	out := make([]string, 0, len(specs))
	for _, sp := range specs {
		out = append(out, sp.Name)
	}
	return out
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// beginTurnTrace 分配本次 RunTurn 的序号（自 1 起）。
func (s *Session) beginTurnTrace() uint64 {
	return s.turnSeq.Add(1)
}

// endTurnTrace 落盘本次 RunTurn 的终态摘要（携带 turnID 作为序号）。
func (s *Session) endTurnTrace(turnID uint64, tt TurnTrace) {
	tt.Seq = turnID
	if s.recall != nil && s.skillNames != nil {
		tt.VisibleSkills = s.skillNames()
	}
	s.appendTurnTrace(tt)
}

// failTurn 在 RunTurn 因错误提前返回时补写终态摘要，保证失败轨迹同样可追溯。
//
// steps / continuations 必须由调用点显式传入：result.Steps 只在正常收口时才赋值，
// 中途失败时恒为 0；而审批中断与熔断收尾两条路径用的是 guard.Stats().Steps。
// 两条口径必须一致，否则同一种失败在 Trace 里的步数会忽大忽小。
func (s *Session) failTurn(turnID uint64, turnStart time.Time, steps int, compacted bool, continuations int, err error) error {
	s.endTurnTrace(turnID, TurnTrace{
		Steps:         steps,
		Compacted:     compacted,
		Continuations: continuations,
		DurationMs:    time.Since(turnStart).Milliseconds(),
		Error:         errString(err),
	})
	return err
}

// stepTrace 组装单步记录；phase 区分主循环与熔断收尾。
func stepTrace(stepNo int, phase string, p provider.Provider, req provider.TurnRequest, resp provider.TurnResponse, weights provider.UsageWeights, durMs int64) StepTrace {
	return StepTrace{
		Step:           stepNo,
		Provider:       p.Name(),
		Model:          p.Model(),
		Phase:          phase,
		Thinking:       string(req.ThinkingLevel),
		MaxTokens:      req.MaxTokens,
		Temperature:    req.Temperature,
		WebSearch:      req.WebSearch,
		DisableToolUse: req.DisableToolUse,
		Tools:          toolNamesOf(req.Tools),
		HistoryLen:     len(req.Messages),
		StopReason:     string(resp.StopReason),
		Usage:          resp.Usage,
		WeightedUnits:  resp.Usage.WeightedUnits(weights),
		DurationMs:     durMs,
	}
}
