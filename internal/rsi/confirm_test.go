package rsi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfirmationRequiresBothAuditedBlocks(t *testing.T) {
	good := func() RoundResult {
		return RoundResult{Outcome: "passed", Decision: &Decision{Accepted: true, Comparison: PairedComparison{ValidPairs: 18}}, Audit: &Audit{Pass: true, Pairs: 15}}
	}
	c := Confirmation{Blocks: []RoundResult{good(), good()}}
	c.finish()
	if !c.Stable {
		t.Fatal("complete confirmation rejected")
	}
	for _, mutate := range []func(*RoundResult){
		func(r *RoundResult) { r.Audit = nil },
		func(r *RoundResult) { r.Audit.Pass = false },
		func(r *RoundResult) { r.Decision.Accepted = false },
		func(r *RoundResult) { r.Decision.Diagnostic = true },
		func(r *RoundResult) { r.Decision.Comparison.DroppedPairs = 1 },
		func(r *RoundResult) { r.Outcome = "audit_blocked" },
	} {
		for i := range 2 {
			c.Blocks = []RoundResult{good(), good()}
			mutate(&c.Blocks[i])
			c.finish()
			if c.Stable {
				t.Fatal("unstable confirmation credited")
			}
		}
	}
	c.Blocks = []RoundResult{good()}
	c.finish()
	if c.Stable {
		t.Fatal("first pass alone cannot count")
	}
}

func TestConfirmAuditReadOnly(t *testing.T) {
	r := round{proto: protocol{auditOnly: true}}
	path := filepath.Join(t.TempDir(), "result.json")
	value := Audit{Pass: true, Pairs: 15}
	if r.receipt(path, value) == nil {
		t.Fatal("no receipt")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("audit created file")
	}
	if err := save(path, value); err != nil {
		t.Fatal(err)
	}
	if err := r.receipt(path, value); err != nil {
		t.Fatal(err)
	}
	changed := value
	changed.Pass = false
	if r.receipt(path, changed) == nil || r.receipt(path, value) != nil {
		t.Fatal("changed or replaced receipt")
	}
	if _, err := VerifyConfirmation(t.Context(), "../outside"); err == nil {
		t.Fatal("unsafe identifier")
	}
}
