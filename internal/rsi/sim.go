package rsi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Entry associates a reviewed procedure with its evidence, never task answers.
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

// Only reviewed procedure text travels. A training verdict does not establish
// transfer, and the analyst must not treat rejected advice as a default.
func lesson(e Entry) string {
	if e.Diagnostic || e.Decision.Diagnostic || e.Decision.Comparison.Invalid {
		return ""
	}
	rule := strings.TrimSpace(strings.ReplaceAll(e.Lesson, "\n", " "))
	if rule == "" || restricted.MatchString(rule) {
		return ""
	}
	switch {
	case e.Decision.Skill != nil && e.Decision.Skill.Used.Pairs == 0,
		e.Decision.Tool != nil && e.Decision.Tool.Used.Pairs == 0,
		e.Decision.Review != nil && e.Decision.Review.Triggered.Pairs == 0:
		return "No observed intervention. Untested procedure: " + rule
	case e.Decision.Accepted:
		return "Passed training selection. Revalidate before reuse: " + rule
	default:
		return "Failed training selection. Do not assume a benefit: " + rule
	}
}

// Lessons returns a bounded Markdown file directly usable by -experience.
func Lessons(history []Entry) (string, error) {
	var lines []string
	size := 0
	for i := len(history) - 1; i >= 0; i-- {
		if s := lesson(history[i]); s != "" {
			line := "- " + s + "\n"
			if size+len(line) > maxExperienceBytes {
				continue
			}
			size += len(line)
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("no portable procedure in this history")
	}
	slices.Reverse(lines)
	return strings.Join(lines, ""), nil
}
