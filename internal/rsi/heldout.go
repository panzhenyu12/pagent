package rsi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (r *round) audit(ctx context.Context) error {
	a, _, err := r.measure(ctx, "control", heldout)
	if err != nil {
		return err
	}
	b, _, err := r.measure(ctx, "candidate", heldout)
	if err != nil {
		return err
	}
	d, err := Select(a, b, SelectionOptions{Diagnostic: true})
	if err != nil {
		return err
	}
	audit := auditVerdict(d)
	r.result.Audit = &audit
	return r.receipt(filepath.Join(r.dir, "audit.json"), r.result.Audit)
}

func auditVerdict(d Decision) Audit {
	c := d.Comparison
	// Only a veto. No holdout task IDs, answers, feedback or per-task deltas
	// enter the mentor requests, edit ledger or training decision.
	return Audit{c.ValidPairs, c.IncumbentScore, c.CandidateScore, d.Diagnostic && c.ValidPairs > 0 && !c.Invalid && c.DroppedPairs == 0 && c.DeltaS >= 0 && len(d.CriticalRegressions) == 0 && !slices.Contains(d.Reasons, "empty_candidate")}
}
func (r *round) tag() error {
	name := "rsi/" + r.opt.Domain + "/" + r.id
	if ref, err := resolve(r.inc, "refs/tags/"+name); err == nil {
		if ref != r.result.Changes.Head {
			return fmt.Errorf("conflicting tag")
		}
		return nil
	}
	_, err := gitRead(r.inc, "tag", name, r.result.Changes.Head)
	return err
}
func (r *round) recoverPromotion(base, head string) (*RoundResult, error) {
	b, err := os.ReadFile(filepath.Join(r.dir, "pending.json"))
	if err != nil || strictJSON(b, &r.result) != nil || r.result.Options != r.opt || r.result.Outcome != "promoted" || r.result.Base != base || r.result.Changes.Head != head ||
		r.result.Decision == nil || !r.result.Decision.Accepted || r.result.Audit == nil || !r.result.Audit.Pass {
		return nil, fmt.Errorf("incumbent changed during round")
	}
	if _, err = InspectCandidate(r.inc, base, head); err != nil {
		return nil, err
	}
	if err = r.tag(); err != nil {
		return nil, err
	}
	return &r.result, save(filepath.Join(r.dir, "result.json"), r.result)
}

// Heldout returns only the sealed aggregate for an already measured round.
func Heldout(domain string, n int) (Audit, error) {
	var a Audit
	if !domainName.MatchString(domain) || n < 1 {
		return a, fmt.Errorf("invalid domain or round")
	}
	b, err := os.ReadFile(filepath.Join("runs", domain, fmt.Sprintf("r%02d", n), "result.json"))
	if err != nil {
		return a, err
	}
	var result RoundResult
	if err = strictJSON(b, &result); err != nil {
		return a, err
	}
	if result.Audit == nil {
		return a, fmt.Errorf("no audit for %s candidate", strings.TrimSpace(result.Outcome))
	}
	return *result.Audit, nil
}
