package rsi

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

type measurement int

const (
	training measurement = iota
	heldout
	transfer
)

// Diagnostic tasks come from the pinned evaluator, even if the incumbent
// predates this suite. Refuse reuse of training or sealed audit material.
func disjoint(probes []TaskSpec, others ...[]TaskSpec) error {
	for _, p := range probes {
		for _, set := range others {
			for _, t := range set {
				if strings.EqualFold(p.ID, t.ID) || strings.Join(strings.Fields(p.Prompt), " ") == strings.Join(strings.Fields(t.Prompt), " ") || p.FixtureHash != "" && strings.EqualFold(p.FixtureHash, t.FixtureHash) {
					return fmt.Errorf("transfer overlaps training or audit data")
				}
			}
		}
	}
	return nil
}

// Run even for rejected edits, after selection. No diagnostic rows or
// outcomes go into the analyst, history, selection score or promotion gate.
func (r *round) transferCheck(ctx context.Context) error {
	a, _, err := r.measure(ctx, "control", transfer)
	if err != nil {
		return err
	}
	b, _, err := r.measure(ctx, "candidate", transfer)
	if err != nil {
		return err
	}
	d, err := Select(a, b, SelectionOptions{Diagnostic: true})
	if err != nil {
		return err
	}
	if d.Comparison.Invalid || d.Comparison.DroppedPairs != 0 || !d.Diagnostic || d.Accepted {
		return fmt.Errorf("incomplete or invalid transfer comparison")
	}
	if r.opt.Skill != "" {
		if err = d.assessSkill(r.cand, filepath.Join(r.dir, "transfer-candidate"), r.result.Changes, a, b); err != nil {
			return err
		}
	}
	r.result.Transfer = &d
	return save(filepath.Join(r.dir, "transfer.json"), d)
}
