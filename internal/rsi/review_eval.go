package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/reconcile"
)

// Eligible is determined from the task before sampling. Triggered is selected
// on the candidate's draft, so compare it with that exact draft as well.
type ReviewReport struct {
	Eligible     ReviewPair `json:"eligible"`
	Parsed       int        `json:"parsed"`
	CrossChecked int        `json:"cross_checked"`
	Triggered    ReviewPair `json:"triggered"`
	Untriggered  ReviewPair `json:"untriggered"`
	DraftToFinal ReviewPair `json:"draft_to_final"`
}
type ReviewPair struct {
	Pairs        int     `json:"pairs"`
	PassedBefore int     `json:"passed_before"`
	PassedAfter  int     `json:"passed_after"`
	Fixed        int     `json:"fixed"`
	Hurt         int     `json:"hurt"`
	TokensBefore int     `json:"tokens_before"`
	TokensAfter  int     `json:"tokens_after"`
	UnitsBefore  float64 `json:"units_before"`
	UnitsAfter   float64 `json:"units_after"`
}

func (p *ReviewPair) add(a, b TrialResult) {
	p.Pairs++
	if a.EffectiveScore() == 1 {
		p.PassedBefore++
	}
	if b.EffectiveScore() == 1 {
		p.PassedAfter++
	}
	if a.EffectiveScore() < b.EffectiveScore() {
		p.Fixed++
	}
	if a.EffectiveScore() > b.EffectiveScore() {
		p.Hurt++
	}
	p.TokensBefore += a.Usage.TotalTokens()
	p.TokensAfter += b.Usage.TotalTokens()
	p.UnitsBefore += a.WeightedUnits
	p.UnitsAfter += b.WeightedUnits
}

// Replay continuation boundaries, tool resets, and the single allowed
// intervention. No expected answer enters the checker or the policy.
func inspectDraft(ctx context.Context, t TaskSpec, row TrialResult, rule string, events []agent.SessionEvent) (*TrialResult, reconcile.Result, error) {
	var draft *TrialResult
	var check reconcile.Result
	var answer string
	var billed provider.NormalizedUsage
	var step *agent.StepTrace
	var seen, ready bool
	steps := 0
	guard := agent.DefaultLoopGuardConfig()
	if row.Limits != "" {
		var repeat, tokens int
		if n, err := fmt.Sscanf(row.Limits, "%d/%f/%d/%d", &guard.MaxSteps, &guard.MaxWeightedBudget, &repeat, &tokens); err != nil || n != 4 {
			return nil, check, fmt.Errorf("invalid review limits")
		}
	}
	for _, e := range events {
		if e.HookFailure != "" {
			return nil, check, fmt.Errorf("hook failure")
		}
		if e.Step != nil {
			steps++
			step = e.Step
			if !seen || step.Step != steps {
				return nil, check, fmt.Errorf("invalid step sequence")
			}
			billed = billed.Add(step.Usage)
			ready = false
		}
		m := e.Message
		if e.Origin == agent.OriginHook {
			if m == nil || m.Role != provider.RoleUser || e.OriginSubtype != agent.SubtypeBeforeComplete || draft != nil || !ready {
				return nil, check, fmt.Errorf("unexpected review")
			}
			check = reconcile.Check(t.Prompt, answer)
			if check.Reason == "" || m.Content != strings.TrimSpace(check.Reason+" "+rule) {
				return nil, check, fmt.Errorf("review not justified by draft")
			}
			d := row
			d.Answer, d.Usage, d.WeightedUnits, d.Validity = answer, billed, cost(billed).Units, ValidityOK
			d.Grade = Grade(ctx, t.Grader, "", answer)
			if d.Grade.Error != "" {
				return nil, check, fmt.Errorf("draft grade failed")
			}
			draft = &d
			answer, ready = "", false
			continue
		}
		if m == nil {
			continue
		}
		switch m.Role {
		case provider.RoleUser:
			if e.Origin == agent.OriginUser && !seen && m.Content == t.Prompt {
				seen = true
			} else if e.Origin != agent.OriginSynthetic || e.OriginSubtype != agent.SubtypeContinuation || step == nil || step.StopReason != string(provider.StopMaxTokens) {
				return nil, check, fmt.Errorf("unexpected user note")
			}
		case provider.RoleAssistant:
			if step == nil {
				return nil, check, fmt.Errorf("missing model step")
			}
			if len(m.ToolCalls) > 0 {
				answer = ""
				ready = false
				continue
			}
			answer += m.Content
			ready = step.Phase == "loop" && step.StopReason != string(provider.StopMaxTokens) && steps < guard.MaxSteps && cost(billed).Units < guard.MaxWeightedBudget*(1-guard.ReserveRatio)
		}
	}
	if billed != row.Usage {
		return nil, check, fmt.Errorf("usage mismatch")
	}
	if row.Validity == ValidityOK {
		if !seen || steps == 0 || steps != row.Steps || answer != row.Answer || draft != nil && draft.Usage == row.Usage {
			return nil, check, fmt.Errorf("incomplete or inconsistent review trace")
		}
		if draft == nil && ready && !row.StoppedByGuard && !row.Truncated {
			check = reconcile.Check(t.Prompt, answer)
			if check.Reason != "" {
				return nil, check, fmt.Errorf("missing review")
			}
		}
	}
	return draft, check, nil
}

// Only the audited, sorted arms from measure are used here.
func reviewPairs(ctx context.Context, tasks []TaskSpec, a, b []TrialResult, rule string) (*ReviewReport, error) {
	specs := map[string]TaskSpec{}
	for _, t := range tasks {
		specs[t.ID] = t
	}
	if len(a) != len(b) {
		return nil, fmt.Errorf("incomplete arms")
	}
	report := new(ReviewReport)
	for i, row := range b {
		task, ok := specs[row.TaskID]
		if !ok || trialOrder(a[i], row) != 0 || task.fingerprint() != row.TaskFingerprint {
			return nil, fmt.Errorf("unexpected review pair")
		}
		if row.Validity == ValidityInfraFailure || a[i].Validity == ValidityInfraFailure {
			continue
		}
		events, err := agent.LoadAllSessionEvents(row.TracePath)
		if err != nil {
			return nil, err
		}
		d, check, err := inspectDraft(ctx, task, row, rule, events)
		if err != nil {
			return nil, fmt.Errorf("%s#%d: %w", row.TaskID, row.TrialIdx, err)
		}
		if reconcile.Eligible(task.Prompt) {
			report.Eligible.add(a[i], row)
		}
		if check.Parsed {
			report.Parsed++
		}
		if check.CrossChecked {
			report.CrossChecked++
		}
		if d == nil {
			report.Untriggered.add(a[i], row)
			continue
		}
		report.Triggered.add(a[i], row)
		report.DraftToFinal.add(*d, row)
	}
	return report, nil
}

// A post-draft hook cannot claim savings from unrelated samples. This veto
// can never promote a candidate rejected by the ordinary paired selector.
func (d *Decision) applyReview(report *ReviewReport) {
	d.Review = report
	p := report.DraftToFinal
	var reason string
	switch {
	case p.Pairs == 0:
		reason = "no_hook_activation"
		d.Novel = false
	case p.Fixed <= p.Hurt:
		reason = "no_review_gain"
	}
	if reason != "" {
		if d.Accepted {
			d.Reasons = nil
		}
		d.Accepted = false
		d.Reasons = append(d.Reasons, reason)
	}
}

func (r *round) assessReview(ctx context.Context, d *Decision, a, b []TrialResult, rule string) error {
	if !slices.Equal(r.result.Changes.Added, []string{"BeforeComplete"}) {
		return fmt.Errorf("missing approved BeforeComplete hook")
	}
	tasks, err := loadSuite(r.inc, r.opt.Split, false, false)
	if err != nil {
		return err
	}
	report, err := reviewPairs(ctx, tasks, a, b, rule)
	if err != nil {
		return err
	}
	r.result.HookTrials = report.Triggered.Pairs
	d.applyReview(report)
	return nil
}

// ReplayReview rechecks the trusted review and calculator templates against local traces.
func ReplayReview(ctx context.Context, root, split, candidateFile string, changes Changes, a, b []TrialResult, d *Decision) error {
	if slices.Equal(changes.Components, []string{"skill"}) {
		return d.assessSkill(root, filepath.Dir(candidateFile), changes, a, b)
	}
	if slices.Equal(changes.Added, []string{"RegisterExtraTools"}) {
		enabled, err := approvedCalculator(root, changes.Head)
		if err != nil {
			return err
		}
		if enabled {
			return d.calculator(ctx, a, b, filepath.Dir(candidateFile))
		}
	}
	if !slices.Equal(changes.Added, []string{"BeforeComplete"}) || d.Comparison.Invalid || d.Diagnostic {
		return nil
	}
	src, err := gitRead(root, "show", changes.Head+":"+hookDir+"/pipeline.go")
	if err != nil {
		return err
	}
	_, tail, ok := strings.Cut(src, "\nconst reviewNote = ")
	if !ok {
		return nil
	}
	literal, _, _ := strings.Cut(tail, "\n")
	rule, err := strconv.Unquote(literal)
	if err != nil {
		return err
	}
	_, expected, err := renderReview(proposal{Component: "control_flow", Rule: rule})
	if err != nil || string(expected) != src {
		return fmt.Errorf("unrecognized reconciliation template")
	}
	if split == "" {
		var meta struct{ Options struct{ Split string } }
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(candidateFile), "..", "manifest.json"))
		if err != nil || json.Unmarshal(raw, &meta) != nil {
			return fmt.Errorf("missing review suite: supply -split or a round manifest")
		}
		split = meta.Options.Split
	}
	if !splitName.MatchString(split) {
		return fmt.Errorf("unknown review split")
	}
	tasks, err := loadSuite(root, split, false, false)
	if err != nil {
		return err
	}
	if len(tasks) == 0 || len(b)%len(tasks) != 0 {
		return fmt.Errorf("incomplete review split")
	}
	dir, err := filepath.Abs(filepath.Dir(candidateFile))
	if err != nil {
		return err
	}
	// Use local sibling traces exclusively, never arbitrary JSONL paths.
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, trialOrder)
	slices.SortFunc(b, trialOrder)
	k := len(b) / len(tasks)
	for i := range b {
		row := &b[i]
		t := tasks[i/k]
		if row.TaskID != t.ID || row.TrialIdx != i%k {
			return fmt.Errorf("review task mismatch")
		}
		row.TracePath = filepath.Join(dir, "traces", fmt.Sprintf("%s_t%d.jsonl", sanitizeTrialSlug(t.ID), row.TrialIdx))
		if fi, err := os.Lstat(row.TracePath); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("expected regular sibling trace")
		}
	}
	report, err := reviewPairs(ctx, tasks, a, b, rule)
	if err != nil {
		return err
	}
	d.applyReview(report)
	return nil
}
