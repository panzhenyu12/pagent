package rsi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
)

// Entry stores numerical evidence and attribution only, never model answers.
type Entry struct {
	Lesson     string   `json:"lesson,omitempty"`
	TaskSet    string   `json:"task_set,omitempty"`
	ID         string   `json:"id"`
	Problem    string   `json:"problem_cluster,omitempty"`
	Hypothesis string   `json:"hypothesis,omitempty"`
	Model      string   `json:"policy_model"`
	Suite      string   `json:"suite"`
	Control    string   `json:"control_digest"`
	Commit     string   `json:"harness_commit,omitempty"`
	Changes    Changes  `json:"changes"`
	Diagnostic bool     `json:"diagnostic"`
	Predicted  []string `json:"predicted_affected,omitempty"`
	Hit        []string `json:"hit,omitempty"`
	Unexpected []string `json:"unpredicted_regressions,omitempty"`
	Decision   Decision `json:"decision"`
}

// Separate the experiment identity from the incumbent measurement. Order on
// disk is irrelevant. Neither prompts nor model answers enter the ledger.
func Evidence(rows []TrialResult) (string, string) {
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, trialOrder)
	suite, control := sha256.New(), sha256.New()
	s, c := json.NewEncoder(suite), json.NewEncoder(control)
	for _, r := range sorted {
		_ = s.Encode([]any{r.TaskID, r.TrialIdx, r.FixtureHash, r.TaskFingerprint, r.Critical, r.ToolFree, r.PolicyProvider, r.PolicyModel, r.Thinking, r.Temperature, r.Limits})
		_ = c.Encode([]any{r.TaskID, r.TrialIdx, r.TracePath, r.HarnessFingerprint, r.Validity, r.EffectiveScore(), r.Usage, r.DurationMs})
	}
	return fmt.Sprintf("%x", suite.Sum(nil)), fmt.Sprintf("%x", control.Sum(nil))
}

func Attribute(e Entry) Entry {
	e.Hit, e.Unexpected = nil, nil
	for _, t := range e.Decision.Comparison.TaskDeltas {
		if slices.Contains(e.Predicted, t.TaskID) {
			if t.DeltaScore > epsilon {
				e.Hit = append(e.Hit, t.TaskID)
			}
		} else if t.DeltaScore < -epsilon {
			e.Unexpected = append(e.Unexpected, t.TaskID)
		}
	}
	return e
}

// TaskSet identifies the frozen cases independently of inference settings.
func TaskSet(rows []TrialResult) string {
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, trialOrder)
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, r := range sorted {
		_ = enc.Encode([]any{r.TaskID, r.TrialIdx, r.FixtureHash, r.TaskFingerprint, r.Critical, r.ToolFree})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
