package agent

import "github.com/panzhenyu12/pagent/internal/provider"

// TraceStats deliberately excludes message content, call arguments, and raw errors.
type TraceStats struct {
	HookFailures  int                      `json:"hook_failures,omitempty"`
	HookNotes     int                      `json:"hook_notes,omitempty"`
	Sessions      int                      `json:"sessions"`
	Turns         int                      `json:"turns"`
	TurnErrors    int                      `json:"turn_errors"`
	GuardStops    int                      `json:"guard_stops"`
	Steps         int                      `json:"steps"`
	ToolCalls     int                      `json:"tool_calls"`
	RepeatedCalls int                      `json:"repeated_calls"`
	ToolErrors    int                      `json:"tool_errors"`
	Blocked       int                      `json:"blocked"`
	Denied        int                      `json:"denied"`
	Canceled      int                      `json:"canceled"`
	Usage         provider.NormalizedUsage `json:"usage"`
}

// AddSession consumes all events, including pre-snapshot turns. Repeats use the
// same argument normalization and per-turn scope as LoopGuard.
func (stats *TraceStats) AddSession(events []SessionEvent) {
	seen := map[string]bool{}
	active := false
	for _, ev := range events {
		switch ev.Type {
		case EventHook:
			if ev.HookFailure != "" {
				stats.HookFailures++
			}
		case EventStep:
			if ev.Step != nil {
				active = true
				stats.Steps++
				stats.Usage = stats.Usage.Add(ev.Step.Usage)
			}
		case EventUsage:
			if ev.Usage != nil {
				active = true
				stats.Usage = stats.Usage.Add(*ev.Usage)
			}
		case EventTurn:
			clear(seen)
			if ev.Turn == nil {
				continue
			}
			active = true
			stats.Turns++
			if ev.Turn.StoppedByGuard {
				stats.GuardStops++
			}
			if ev.Turn.Error != "" {
				stats.TurnErrors++
			}
		case EventReset:
			clear(seen)
		case EventMessage:
			m := ev.Message
			if m == nil {
				continue
			}
			active = true
			if ev.Origin == OriginHook {
				stats.HookNotes++
			}
			if m.Role == provider.RoleUser && ev.Origin != OriginSynthetic && ev.Origin != OriginHook {
				clear(seen)
			}
			for _, call := range m.ToolCalls {
				stats.ToolCalls++
				fp := toolCallFingerprint(call.Name, call.Arguments)
				if seen[fp] {
					stats.RepeatedCalls++
				}
				seen[fp] = true
			}
			outcomes := map[string]ToolResultOrigin{}
			for _, item := range ev.ToolResults {
				outcomes[item.CallID] = item.Outcome
			}
			for _, result := range m.ToolResults {
				switch outcomes[result.CallID] {
				case ToolResultBlocked:
					stats.Blocked++
				case ToolResultDeniedAI, ToolResultDeniedUser, ToolResultDeniedReadOnly:
					stats.Denied++
				case ToolResultCanceled:
					stats.Canceled++
				default:
					if result.IsError {
						stats.ToolErrors++
					}
				}
			}
		}
	}
	if active {
		stats.Sessions++
	}
}
