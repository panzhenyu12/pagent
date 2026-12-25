package agent

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

type SkillStats struct {
	CitedActions       int `json:"cited_actions,omitempty"`
	UnmatchedCitations int `json:"unmatched_citations,omitempty"`
	Suggested          int `json:"suggested"`
	Requested          int `json:"requested"`
	Read               int `json:"read"`
	Truncated          int `json:"truncated"`
	Revisited          int `json:"revisited"`
	Complete           int `json:"complete"`
	Adopted            int `json:"adopted"`
	Passed             int `json:"passed"`
	Failed             int `json:"failed"`
	Stale              int `json:"stale"`
}

func (s *SkillStats) add(uses []skill.Use) {
	for _, u := range uses {
		s.CitedActions += u.CitedActions
		s.UnmatchedCitations += u.UnmatchedCitations
		if u.Suggested {
			s.Suggested++
		}
		if u.Requested {
			s.Requested++
		}
		if u.Read {
			s.Read++
		}
		if u.Truncated {
			s.Truncated++
		}
		if u.Revisited {
			s.Revisited++
		}
		if u.Complete {
			s.Complete++
		}
		if u.Adopted {
			s.Adopted++
		}
		switch u.Check {
		case "passed":
			s.Passed++
		case "failed":
			s.Failed++
		case "stale":
			s.Stale++
		}
	}
}

// TraceStats deliberately excludes message content, call arguments, and raw errors.
type TraceStats struct {
	Skills SkillStats `json:"skills"`
	RetryStats
	Timeouts          int                      `json:"tool_timeouts,omitempty"`
	Nonzero           int                      `json:"nonzero_exits,omitempty"`
	Truncations       int                      `json:"truncated_results,omitempty"`
	ArtifactFollowups int                      `json:"artifacts_revisited,omitempty"`
	TurnsWithErrors   int                      `json:"turns_with_tool_errors,omitempty"`
	SameToolSuccess   int                      `json:"same_tool_success_after_error,omitempty"`
	HookFailures      int                      `json:"hook_failures,omitempty"`
	HookNotes         int                      `json:"hook_notes,omitempty"`
	Sessions          int                      `json:"sessions"`
	Turns             int                      `json:"turns"`
	TurnErrors        int                      `json:"turn_errors"`
	GuardStops        int                      `json:"guard_stops"`
	Steps             int                      `json:"steps"`
	ToolCalls         int                      `json:"tool_calls"`
	RepeatedCalls     int                      `json:"repeated_calls"`
	ToolErrors        int                      `json:"tool_errors"`
	Blocked           int                      `json:"blocked"`
	Denied            int                      `json:"denied"`
	Canceled          int                      `json:"canceled"`
	Usage             provider.NormalizedUsage `json:"usage"`
}

// AddSession consumes all events, including pre-snapshot turns. Repeats use the
// same argument normalization and per-turn scope as LoopGuard.
func (stats *TraceStats) AddSession(events []SessionEvent) {
	var retry RetryTracker
	var msgs []provider.Message
	seen := map[string]bool{}
	pending := map[string]bool{}
	artifacts := map[string]bool{}
	failed := false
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
			if ev.Turn != nil && len(ev.Turn.Skills) > 0 {
				stats.Skills.add(ev.Turn.Skills)
			} else {
				stats.Skills.add(skillActivity(msgs, nil))
			}
			msgs = nil
			clear(pending)
			retry = RetryTracker{}
			failed = false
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
			msgs = nil
			clear(artifacts)
			clear(pending)
			retry = RetryTracker{}
			failed = false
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
				clear(pending)
				retry = RetryTracker{}
				failed = false
			}
			if ev.Origin == OriginUser {
				msgs = nil
			}
			if len(m.ToolCalls) > 0 || len(m.ToolResults) > 0 {
				msgs = append(msgs, *m)
			}
			if len(m.ToolCalls) > 0 {
				retry.BeginBatch()
			}
			for _, call := range m.ToolCalls {
				args := withoutCitation(call.Name, call.Arguments)
				retry.Call(call.ID, call.Name, args)
				if call.Name == "read_artifact" {
					var args struct {
						ID string `json:"artifact_id"`
					}
					if json.Unmarshal(call.Arguments, &args) == nil && artifacts[args.ID] {
						delete(artifacts, args.ID)
						stats.ArtifactFollowups++
					}
				}
				stats.ToolCalls++
				fp := toolCallFingerprint(call.Name, args)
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
						retry.Result(&stats.RetryStats, result.CallID, result.ToolName, true)
						if !failed {
							stats.TurnsWithErrors++
							failed = true
						}
						pending[result.ToolName] = true
						if code, _ := toolErrorCode(result.Content); code == "timeout" {
							stats.Timeouts++
						}
						continue
					}
					if match := artifactMarker.FindStringSubmatch(result.Content); match != nil {
						stats.Truncations++
						artifacts[match[1]] = true
					}
					if result.ToolName == "exec" {
						line, _, _ := strings.Cut(result.Content, "\n")
						if raw, ok := strings.CutPrefix(line, "exit_code: "); ok {
							if code, err := strconv.Atoi(raw); err == nil && code != 0 {
								stats.Nonzero++
								continue
							}
						}
					}
					retry.Result(&stats.RetryStats, result.CallID, result.ToolName, false)
					// A later successful call to this tool is a signal only.
					// It cannot establish recovery of the original operation.
					if pending[result.ToolName] {
						delete(pending, result.ToolName)
						stats.SameToolSuccess++
					}
				}
			}
		}
	}
	if active {
		stats.Sessions++
	}
}
