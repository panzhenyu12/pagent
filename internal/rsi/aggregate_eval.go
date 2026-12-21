package rsi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/rsi/aggregate"
)

type ToolReport struct {
	Exposed int        `json:"exposed"`
	Calls   int        `json:"calls"`
	Errors  int        `json:"errors"`
	Used    ReviewPair `json:"used"`
	Unused  ReviewPair `json:"unused"`
}

// A listed capability costs input tokens even if never invoked. Credit
// actual use only after matching call IDs and recomputing the returned JSON.
func checkCalculator(ctx context.Context, events []agent.SessionEvent) (exposed bool, calls, errors int, err error) {
	const name = "xt_" + aggregate.Name
	pending := map[string]string{}
	for _, e := range events {
		if e.HookFailure != "" || e.Origin == agent.OriginHook {
			return false, 0, 0, fmt.Errorf("unexpected hook intervention")
		}
		if e.Step != nil && slices.Contains(e.Step.Tools, name) {
			exposed = true
		}
		if e.Message == nil {
			continue
		}
		for _, c := range e.Message.ToolCalls {
			if c.Name != name {
				continue
			}
			if _, exists := pending[c.ID]; exists || !exposed || c.ID == "" {
				return false, 0, 0, fmt.Errorf("unregistered or duplicate calculator call")
			}
			pending[c.ID] = string(c.Arguments)
			calls++
		}
		for _, r := range e.Message.ToolResults {
			if r.ToolName != name {
				continue
			}
			args, ok := pending[r.CallID]
			if !ok {
				return false, 0, 0, fmt.Errorf("orphan calculator result")
			}
			delete(pending, r.CallID)
			if r.IsError || strings.HasPrefix(r.Content, "[output truncated:") {
				errors++
				continue
			}
			want, e := aggregate.Run(ctx, args)
			if e != nil || want != r.Content {
				return false, 0, 0, fmt.Errorf("calculator output mismatch")
			}
		}
	}
	if len(pending) != 0 {
		return false, 0, 0, fmt.Errorf("missing calculator result")
	}
	return
}

func (d *Decision) calculator(ctx context.Context, a, b []TrialResult, dir string) error {
	if d.Comparison.Invalid || d.Diagnostic {
		return nil
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, trialOrder)
	slices.SortFunc(b, trialOrder)
	report := new(ToolReport)
	for i, row := range b {
		if row.Validity == ValidityInfraFailure || a[i].Validity == ValidityInfraFailure {
			continue
		}
		path := filepath.Join(dir, "traces", fmt.Sprintf("%s_t%d.jsonl", sanitizeTrialSlug(row.TaskID), row.TrialIdx))
		if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("missing regular calculator trace")
		}
		events, err := agent.LoadAllSessionEvents(path)
		if err != nil {
			return err
		}
		offered, calls, failures, err := checkCalculator(ctx, events)
		if err != nil {
			return err
		}
		if row.Validity == ValidityOK && offered == row.ToolFree {
			return fmt.Errorf("unexpected calculator availability on %s", row.TaskID)
		}
		if offered {
			report.Exposed++
		}
		report.Calls += calls
		report.Errors += failures
		if calls > failures {
			report.Used.add(a[i], row)
		} else {
			report.Unused.add(a[i], row)
		}
	}
	d.Tool = report
	if report.Used.Pairs == 0 {
		if d.Accepted {
			d.Reasons = nil
		}
		d.Accepted = false
		d.Novel = false
		d.Reasons = append(d.Reasons, "no_tool_use")
	}
	return nil
}
