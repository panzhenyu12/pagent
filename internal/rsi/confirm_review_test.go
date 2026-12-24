package rsi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

func TestReviewMembership(t *testing.T) {
	spec := GraderSpec{AnswerRegex: []string{"syntax", `\b12\b`, `\b512\b`}}
	var m contentChange
	m.add("12", "rationale\n**512、12**", spec)
	m.add("12 512 12", "12", spec)
	m.add("12,512", "12；512", spec)
	m.add("unclear\n12\n512", "12 512", spec)
	m.add("12 9", "unknown", spec)
	if m != (contentChange{Errors: 2, Repaired: 1, Regressions: 1, Unparsed: 1}) {
		t.Fatalf("%+v", m)
	}
	spec.AnswerRegex[1] = "[12]"
	if _, ok := membership("12", spec); ok {
		t.Fatal("accepted a non-ID grader")
	}
}

func TestReviewFrozenContrast(t *testing.T) {
	rules := []reviewRule{{Name: "generic"}, {Name: "prior", Rule: "Inspect the key."}, {Name: "located", Rule: "Inspect the key. " + review.OutcomeEvidence, OnDemand: true, ConflictsOnly: true, CheckOutcomes: true, CheckPages: true}}
	if err := checkLocatedRules(rules); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*reviewRule){
		func(r *reviewRule) { r.Rule = "Different prompt. " + review.OutcomeEvidence },
		func(r *reviewRule) { r.CheckPages = false },
		func(r *reviewRule) { r.CheckOutcomes = false },
		func(r *reviewRule) { r.OnDemand = false },
		func(r *reviewRule) { r.Name = "prior" },
	} {
		altered := append([]reviewRule(nil), rules...)
		change(&altered[2])
		if checkLocatedRules(altered) == nil {
			t.Fatal("accepted altered contrast")
		}
	}
}

func TestReviewConfirmationVetoes(t *testing.T) {
	good := func() ReviewConfirmation {
		var c ReviewConfirmation
		for i, first := range []string{"prior", "located"} {
			b := &c.Blocks[i]
			b.First = first
			for _, m := range []*reviewMeasurement{&b.Train, &b.Scoped, &b.General} {
				m.Prior.Pairs, m.Located.Pairs = 6, 6
				if m != &b.General {
					m.Triggered = 2
					m.PriorContent = &contentChange{Errors: 2, Repaired: 1}
					m.LocatedContent = &contentChange{Errors: 2, Repaired: 2}
				}
				if m == &b.Train {
					m.Decision = &Decision{Accepted: true, Comparison: PairedComparison{ValidPairs: 6}}
				} else {
					m.Audit = &Audit{Pass: true, Pairs: 6}
				}
			}
		}
		c.finish()
		return c
	}
	if !good().Stable {
		t.Fatal("two successful blocks failed")
	}
	for _, change := range []func(*reviewBlock){
		func(b *reviewBlock) { b.First = "other" },
		func(b *reviewBlock) { b.Train.Decision.Accepted = false },
		func(b *reviewBlock) { b.Train.GuardStops = 1 },
		func(b *reviewBlock) { b.Scoped.GuardStops = 1 },
		func(b *reviewBlock) { b.General.GuardStops = 1 },
		func(b *reviewBlock) { b.Train.Decision.Diagnostic = true },
		func(b *reviewBlock) { b.Train.Decision.Comparison.DroppedPairs = 1 },
		func(b *reviewBlock) { b.Train.LocatedContent.Regressions = 2 },
		func(b *reviewBlock) { b.Train.Located.Pairs-- },
		func(b *reviewBlock) { b.Scoped.Triggered = 0 },
		func(b *reviewBlock) { b.Scoped.LocatedContent.Repaired = 0 },
		func(b *reviewBlock) { b.Scoped.Audit.Pass = false },
		func(b *reviewBlock) { b.General.Audit.Pairs-- },
		func(b *reviewBlock) { b.General.Audit = nil },
	} {
		for i := 0; i < 2; i++ {
			c := good()
			change(&c.Blocks[i])
			c.finish()
			if c.Stable {
				t.Fatal("one batch masked a failed gate")
			}
		}
	}
}

func TestReviewSealedAndOffline(t *testing.T) {
	d := Decision{Diagnostic: true, CriticalRegressions: []string{"private-key"}, Comparison: PairedComparison{ValidPairs: 3}}
	a := auditVerdict(d)
	b, err := json.Marshal(reviewMeasurement{Audit: &a})
	if err != nil || a.Pass || strings.Contains(string(b), "private-key") || strings.Contains(string(b), "decision") {
		t.Fatalf("bad sealed receipt %s", b)
	}
	_, err = reviewBatchForSplit(context.Background(), protocol{auditOnly: true}, RunConfig{}, t.TempDir(), "missing", 100, io.Discard, true)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("offline replay should reject absent trials: %v", err)
	}
}
