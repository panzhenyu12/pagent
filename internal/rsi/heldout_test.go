package rsi

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestHeldoutVetoAndReceiptReuse(t *testing.T) {
	d := Decision{Diagnostic: true, Comparison: PairedComparison{ValidPairs: 15, IncumbentScore: .6, CandidateScore: .6}}
	if !auditVerdict(d).Pass {
		t.Fatal("equal pass rate must be allowed")
	}
	for _, mutate := range []func(*Decision){
		func(v *Decision) { v.Diagnostic = false },
		func(v *Decision) { v.Comparison.DroppedPairs = 1 },
		func(v *Decision) { v.Comparison.Invalid = true },
		func(v *Decision) { v.Comparison.DeltaS = -.1 },
		func(v *Decision) { v.CriticalRegressions = []string{"sensitive"} },
		func(v *Decision) { v.Reasons = []string{"empty_candidate"} },
	} {
		v := d
		mutate(&v)
		if auditVerdict(v).Pass {
			t.Fatal("missed audit veto", v)
		}
	}
	m := &mentorStub{t: t}
	r := newTestRound(t, m)
	t.Chdir(r.home)
	if _, err := gitRead(r.home, "init", "-q", "-b", "test"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.home, "runs", r.opt.Domain, r.id)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	a := auditVerdict(d)
	r.result.Audit = &a
	r.result.Outcome = "promoted"
	if err := save(filepath.Join(path, "result.json"), r.result); err != nil {
		t.Fatal(err)
	}
	saved, err := RunEvolution(context.Background(), r.opt, m, io.Discard)
	if err != nil || !reflect.DeepEqual(saved, &r.result) || m.calls != 0 {
		t.Fatal(saved, err)
	}
	got, err := Heldout(r.opt.Domain, 1)
	if err != nil || got != a {
		t.Fatal(got, err)
	}
	r.opt.K++
	if _, err = RunEvolution(context.Background(), r.opt, m, io.Discard); err == nil {
		t.Fatal("changed protocol")
	}
	for _, domain := range []string{"", "../x", "x/y", "x.lock", "--help"} {
		r.opt.Domain = domain
		if r.opt.validate() == nil {
			t.Fatal(domain)
		}
	}
}

func TestPromotedRoundCrashRecovery(t *testing.T) {
	r := newTestRound(t, &mentorStub{t: t})
	r.inc = t.TempDir()
	setupProposalTree(t, r)
	c, err := r.candidate(goodProposal(), "original")
	if err != nil {
		t.Fatal(err)
	}
	if err = FastForward(r.inc, c); err != nil {
		t.Fatal(err)
	}
	if _, err = r.recoverPromotion(c.Base, c.Head); err == nil {
		t.Fatal("advanced without pending decision")
	}
	r.result.Changes = c
	r.result.Decision = &Decision{Accepted: true}
	r.result.Audit = &Audit{Pass: true}
	r.result.Outcome = "promoted"
	if err = save(filepath.Join(r.dir, "pending.json"), r.result); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = r.recoverPromotion(c.Base, c.Head); err != nil {
			t.Fatal(err)
		}
	}
	if ref, err := resolve(r.inc, "refs/tags/rsi/test/r01"); err != nil || ref != c.Head {
		t.Fatal(ref, err)
	}
}
