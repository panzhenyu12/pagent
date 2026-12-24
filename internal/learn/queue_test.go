package learn

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func pendingTurn(n uint64, p *Proposal) Review {
	return Review{State: "pending", Mode: Context, Digest: "test", Automatic: true, Turn: agent.TurnRef{Seq: n}, Candidate: p}
}

func TestQueueVerifiedChangesSurviveRestart(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	add := Change{Kind: "add", Scope: "queue", Text: "- Inspect the offset.", Reason: "late", Quote: proof}
	more := add
	more.Text = "- Preserve the original timestamp."
	a := pendingTurn(1, patchProposal(t, root, Context, true, correction, add))
	b := pendingTurn(2, patchProposal(t, root, Context, true, add, more))
	b.Turn.StepLimited = true
	file, _ := NewReviewFile(root, root, "batch")
	roundTrip := func(q *Review) *Review {
		if err := file.Save(q); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(file.path)
		if err != nil || strings.Contains(string(raw), proof) {
			t.Fatal("raw quote on disk", err)
		}
		next, err := file.Load()
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	q, detail := Combine(roundTrip(&a), b)
	if !strings.Contains(detail, "1 duplicates") || len(q.Candidate.Changes) != 3 || len(q.Candidate.notes) != 3 || len(q.More) != 0 {
		t.Fatal(detail, q)
	}
	q = roundTrip(q)
	if !slices.Equal(q.References(), []agent.TurnRef{a.Turn, b.Turn}) {
		t.Fatal(q.Origins)
	}
	repeat, _ := Combine(q, b)
	if repeat.Candidate.MarkdownBody != q.Candidate.MarkdownBody || len(repeat.Origins) != 3 {
		t.Fatal("duplicate changed draft")
	}
	alt := correction
	alt.Text = "- Trace only by message ID."
	c := pendingTurn(3, patchProposal(t, root, Context, true, alt))
	q, detail = Combine(q, c)
	q = roundTrip(q)
	if len(q.More) != 1 || q.More[0].State != "conflict" || len(q.More[0].Candidate.Changes) != 2 || q.More[0].Candidate.CanRetry() {
		t.Fatal("missing conflict", detail)
	}
	if _, err := Apply(root, "", q.More[0].Candidate); err == nil {
		t.Fatal("applied conflict")
	}
	if !slices.Equal(q.References(), []agent.TurnRef{a.Turn, b.Turn}) {
		t.Fatal("misattribution", q.Origins)
	}
	saved := saveVersion(t, root, "", q.Candidate, 2)
	body := readVersion(t, saved.SkillPath)
	if !strings.Contains(body, before) || !strings.Contains(body, more.Text) || strings.Count(body, add.Text) != 1 || strings.Contains(body, alt.Text) || strings.Contains(body, correction.Text) {
		t.Fatal(body)
	}
}

func TestQueueKeepsOtherDraftsAndFailures(t *testing.T) {
	makeDraft := func(name, body string) *Proposal {
		return &Proposal{Action: "create", SkillName: name, Description: "Queue", MarkdownBody: body}
	}
	a := pendingTurn(1, makeDraft("first", "- Inspect clocks."))
	b := pendingTurn(2, makeDraft("other", "- Inspect logs."))
	q, _ := Combine(&a, b)
	for _, state := range []string{"skipped", "failed", "truncated", "running"} {
		next, _ := Combine(q, Review{Mode: Context, Digest: "other", State: state})
		if next.Candidate != b.Candidate || next.More[0].Candidate != a.Candidate || ((len(next.More) == 2) != (state != "skipped")) {
			t.Fatal(state, next)
		}
	}
	next := pendingTurn(3, makeDraft("first", "- Inspect clocks.\n- Inspect retries."))
	next.Turn.StepLimited = true
	next.Candidate.notes = []ChangeNote{{Evidence: "duplicate"}, {Evidence: "retry"}}
	next.Candidate.Checks = []Check{{"verified", "duplicate"}, {"verified", "retry"}}
	q, _ = Combine(q, next)
	if len(q.Candidate.notes) != 1 || q.Candidate.notes[0].Evidence != "retry" || len(q.Candidate.Checks) != 1 || q.Candidate.Checks[0].Detail != "retry" {
		t.Fatal("lost evidence", q.Candidate)
	}
	if q.Candidate.MarkdownBody != "- Inspect clocks.\n- Inspect retries." || len(q.References()) != 2 {
		t.Fatal(q)
	}
	q, _ = Combine(q, pendingTurn(4, makeDraft("first", "an incompatible rewrite")))
	if q.Candidate != b.Candidate || q.More[0].State != "conflict" || !strings.Contains(q.More[0].Candidate.MarkdownBody, "Inspect retries") {
		t.Fatal(q)
	}
}

func TestQueueNeverRebasesAndRejectsOldEvidence(t *testing.T) {
	root := t.TempDir()
	saved := saveVersion(t, root, "", initial(), 1)
	a := pendingTurn(1, patchProposal(t, root, Context, true, correction))
	b := pendingTurn(2, patchProposal(t, root, Context, true, Change{Kind: "add", Scope: "jobs", Text: "- Check job status.", Reason: "late", Quote: proof}))
	if err := os.WriteFile(saved.SkillPath, []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	q, _ := Combine(&a, b)
	if len(q.More) != 1 || q.More[0].State != "conflict" {
		t.Fatal(q)
	}
	if _, err := Apply(root, "", q.Candidate); err == nil {
		t.Fatal("overwrote local edit")
	}
	opts := ReviewOptions{Automatic: true, EvidenceStart: 1}
	msgs := []provider.Message{provider.NewUserMessage(proof), provider.NewUserMessage("a fresh observation")}
	if opts.evidence(msgs, "", proof) != "" || opts.evidence(msgs, "", "fresh observation") == "" {
		t.Fatal("wrong evidence window")
	}
}

func TestDirectOppositesAndThirdDraft(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	proposal := func(n uint64, rule string) Review {
		return pendingTurn(n, patchProposal(t, root, Context, true, Change{Kind: "add", Scope: "queue", Reason: "observed", Text: rule, Quote: proof}))
	}
	a := proposal(1, "- Retry delivery.")
	b := proposal(2, "- Do not retry delivery.")
	q, _ := Combine(&a, b)
	if q.State != "conflict" || q.Candidate.CanRetry() {
		t.Fatal(q)
	}
	f, _ := NewReviewFile(root, root, "opposites")
	if err := f.Save(q); err != nil {
		t.Fatal(err)
	}
	q, err := f.Load()
	if err != nil {
		t.Fatal(err)
	}
	q, _ = Combine(q, proposal(3, "- Retry delivery."))
	if q.State != "conflict" || len(q.More) != 0 {
		t.Fatal("disputed rule promoted or duplicated")
	}
	clocks := proposal(4, "- Check clocks.")
	mixed := pendingTurn(4, patchProposal(t, root, Context, true, a.Candidate.Changes[0], clocks.Candidate.Changes[0]))
	q, _ = Combine(q, mixed)
	if q.State != "pending" || len(q.More) != 1 || q.Candidate.MarkdownBody != clocks.Candidate.MarkdownBody || len(q.Candidate.Changes) != 1 {
		t.Fatal("unrelated rule was blocked")
	}
}
