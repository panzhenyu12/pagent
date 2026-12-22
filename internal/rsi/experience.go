package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/experience"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// Validation deliberately accepts only complete natural, paired conflict runs.
// No provider is constructed and missing trials never trigger paid retries.
func ValidateExperience(ctx context.Context, o EvolutionOptions, dir string) (*experience.Evidence, error) {
	out, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var plan struct {
		Engine, Generic, System, Fingerprint, Limits, Policy, Thinking string
		K, Limit, Concurrency                                          int
		Rules                                                          []reviewRule
		Tasks                                                          map[string]string
		Splits                                                         map[string][]string
	}
	if strictJSON(raw, &plan) != nil || len(plan.Rules) != 2 || plan.Rules[0].Name != "generic" || plan.Rules[0].Rule != "" ||
		plan.Rules[0].OnDemand || plan.Rules[0].gate() != "" || !plan.Rules[1].OnDemand || !plan.Rules[1].ConflictsOnly ||
		plan.Generic != agent.ReviewPrompt("") || len(plan.Splits) == 0 || plan.K < 1 || plan.K != o.K || plan.Limit != o.Limit || plan.Concurrency != o.Concurrency {
		return nil, fmt.Errorf("expected a natural two-arm conflict run matching configured sampling and limits")
	}
	encoded, err := json.Marshal(plan.Rules)
	if err != nil {
		return nil, err
	}
	if _, err = reviewRules(encoded); err != nil {
		return nil, err
	}
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return nil, err
	}
	kind, model, _ := strings.Cut(plan.Policy, ":")
	var names []string
	for name := range plan.Splits {
		names = append(names, name)
	}
	slices.Sort(names)
	tasks, groups, err := pairTasks(o, names)
	if err != nil {
		return nil, err
	}
	cfg := RunConfig{Harness: h, HarnessCommit: plan.Engine, PolicyProvider: kind, PolicyModel: model,
		ThinkingLevel: provider.ThinkingLevel(plan.Thinking), MaxSteps: o.MaxSteps, MaxRepeat: o.MaxRepeat, Budget: o.TaskBudget,
		MaxOutputTokens: o.MaxTokens, Tasks: tasks, TrialsPerTask: 1, Concurrency: o.Concurrency}
	if !reflect.DeepEqual(groups, plan.Splits) || len(tasks) != len(plan.Tasks) || plan.System != hashText(h.SystemPrompt) ||
		plan.Fingerprint != h.Fingerprint || cfg.limits() != plan.Limits {
		return nil, fmt.Errorf("different tasks, harness or limits")
	}
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		if t.fingerprint() != plan.Tasks[t.ID] {
			return nil, fmt.Errorf("changed validation task")
		}
		ids[i] = t.ID
	}
	receipt, err := os.ReadFile(filepath.Join(out, "result.json"))
	if err != nil {
		return nil, err
	}
	var saved SelfReviewResult
	if strictJSON(receipt, &saved) != nil || saved.Scripted || saved.Omission || saved.Routed == nil {
		return nil, fmt.Errorf("missing natural review receipt")
	}
	result, err := reviewBatches(ctx, protocol{run: cfg, auditOnly: true}, plan.Rules, plan.K, plan.Limit, out, nil, false, io.Discard)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(result, &saved) || result.Total.Units > float64(plan.Limit) {
		return nil, fmt.Errorf("review receipt failed replay")
	}
	a, b := result.Routed.FromDraft, result.Routed.FromFixed
	return &experience.Evidence{CheckPages: plan.Rules[1].CheckPages, CheckOutcomes: plan.Rules[1].CheckOutcomes, CheckFilters: plan.Rules[1].CheckFilters, CheckContract: plan.Rules[1].CheckContract, Receipt: hashText(string(raw) + "\n" + string(receipt)), Rule: plan.Rules[1].Rule, Tasks: ids,
		Samples: a.Pairs, Before: a.PassedBefore, FixedPass: b.PassedBefore, RoutedPass: a.PassedAfter, Hurt: a.Hurt, FixedUnits: b.UnitsBefore, RoutedUnits: a.UnitsAfter}, nil
}
