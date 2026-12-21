package main

import "testing"

func TestLedgerPerturbations(t *testing.T) {
	const draft = "A:2:7,B:1:-1,合计:3:6"
	for i, want := range []string{"A:3:7,B:1:-1,合计:3:6", "A:2:8,B:1:-1,合计:3:6", "A:2:8,B:1:-2,合计:3:6"} {
		if got, err := perturb(draft, i); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if _, err := perturb(draft, 3); err == nil {
		t.Fatal("unexpected perturbation")
	}
}
