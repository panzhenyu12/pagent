package rsi

import (
	"fmt"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// RouteDecision contains only audit labels. Neither ID nor block participates
// in the decision. A nil Reasons slice means return the existing draft.
type RouteDecision struct {
	TaskID  string   `json:"task_id"`
	Block   int      `json:"block"`
	Reasons []string `json:"reasons"`
}

type RouteResult struct {
	Rule      string          `json:"rule"`
	Decisions []RouteDecision `json:"decisions"`
	FromDraft ReviewPair      `json:"from_draft"`
	FromFixed ReviewPair      `json:"from_fixed"`
	Triggered ReviewPair      `json:"triggered"`
	Skipped   ReviewPair      `json:"skipped_vs_fixed"`
}

func decideRoutes(rows []TrialResult, block int, omitted, conflictsOnly bool) ([]RouteDecision, error) {
	out := make([]RouteDecision, len(rows))
	for i, row := range rows {
		d, err := readDraft(row, "", omitted)
		if err != nil {
			return nil, err
		}
		if d.messages[0].Role != provider.RoleUser {
			return nil, fmt.Errorf("invalid draft boundary")
		}
		reasons := agent.ReviewTriggers(conflictsOnly, d.messages[0].Content, row.Answer, d.messages)
		out[i] = RouteDecision{TaskID: row.TaskID, Block: block + 1, Reasons: reasons}
	}
	return out, nil
}

// Share a continuation only when prompt, history and tool policy are identical.
// Fixed reviews of skipped drafts measure both missed fixes and avoided harms.
func (r *RouteResult) add(choices []RouteDecision, draft, fixed []TrialResult) {
	r.Decisions = append(r.Decisions, choices...)
	for i, d := range draft {
		selected := d
		if len(choices[i].Reasons) > 0 {
			selected = fixed[i]
			r.Triggered.add(d, fixed[i])
		} else {
			r.Skipped.add(d, fixed[i])
		}
		r.FromDraft.add(d, selected)
		r.FromFixed.add(fixed[i], selected)
	}
}
