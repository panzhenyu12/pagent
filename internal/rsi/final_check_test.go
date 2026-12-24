package rsi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

func TestFinalAccounting(t *testing.T) {
	task := TaskSpec{ID: "sealed-example", Grader: GraderSpec{Kind: "regex", AnswerRegex: []string{`^\d+, \d+$`, `\b12\b`, `\b34\b`}}}
	draft := TrialResult{Answer: "11, 34"}
	row := TrialResult{Answer: "12, 33", Steps: 4, Usage: provider.NormalizedUsage{UncachedInput: 26, Output: 15, Reasoning: 12}}
	check := review.OutcomeCheck{Answer: "12, 34", Verified: true, Changed: true, Calls: 2, Lines: 8}
	var a finalArm
	pass, err := a.record(context.Background(), task, draft, row, check, 1)
	if err != nil || !pass || a.Passed != 1 || a.Pairs != 1 || a.Changes != 1 || a.Content.Repaired != 1 || a.Reads != 2 || a.Lines != 8 || a.Cost.Tokens != 41 || a.Steps != 4 {
		t.Fatal(a, err)
	}
	data, _ := json.Marshal(a)
	if strings.Contains(string(data), task.ID) || strings.Contains(string(data), check.Answer) {
		t.Fatal("heldout leak")
	}
	task.Grader.Command = "false"
	if _, err = a.record(context.Background(), task, draft, row, check, 1); err == nil {
		t.Fatal("unexpected command accepted")
	}
}

func TestFinalAccountingGuardAndGeneral(t *testing.T) {
	var a finalArm
	row := TrialResult{Answer: "unchanged", Steps: 6, StoppedByGuard: true, Grade: GradeResult{Passed: true}}
	ok, err := a.record(context.Background(), TaskSpec{}, row, row, review.OutcomeCheck{Answer: row.Answer}, 2)
	if !ok || err != nil || a.Content != nil || a.Guards != 1 {
		t.Fatal(a, err)
	}
	if _, err = CheckFinal(context.Background(), "../outside", false); err == nil {
		t.Fatal("unsafe run name")
	}
}
