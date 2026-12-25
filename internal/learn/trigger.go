package learn

import (
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Signals count opportunities for review, not proof of success. In particular,
// a successful tool invocation does not establish the cause of an incident.
type Signals struct {
	calls      int
	failed     map[string]bool
	hasSuccess bool
}

func (s *Signals) Observe(turn []provider.Message, threshold int, compact bool) string {
	if s.failed == nil {
		s.failed = make(map[string]bool)
	}
	successful, recovered := 0, false
	for _, msg := range turn {
		var failures []string
		for _, result := range msg.ToolResults {
			if result.ToolName == "read_case" || result.ToolName == "read_skill" || result.ToolName == "search_skills" {
				continue
			}
			s.calls++
			_, status := tool.Observe(result)
			if status != tool.Succeeded {
				if status == tool.Failed && result.ToolName != "" {
					failures = append(failures, result.ToolName)
				}
				continue
			}
			successful++
			s.hasSuccess = true
			if s.failed[result.ToolName] {
				recovered = true
			}
		}
		// Results in one parallel batch cannot be retries of each other.
		for _, name := range failures {
			s.failed[name] = true
		}
	}
	switch {
	case recovered:
		return "tool recovery"
	case successful > 0 && threshold > 0 && s.calls >= threshold:
		return "multi-step investigation"
	case compact && s.hasSuccess:
		return "before compaction"
	}
	return ""
}
