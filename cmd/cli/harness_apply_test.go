package main

import (
	"testing"

	iharness "github.com/panzhenyu12/pagent/internal/harness"
)

// TestApplyHarnessOverrides_HarnessWinsWhenNoFlag checks that harness values
// are applied when the user has not explicitly passed the corresponding CLI flag.
func TestApplyHarnessOverrides_HarnessWinsWhenNoFlag(t *testing.T) {
	steps := 50
	budget := 5_000_000.0
	repeat := 4
	tokens := 0
	ws := true
	thinking := ""
	cont := 2
	compact := 0

	harnessSteps := 99
	harnessBudget := 9_000_000.0
	harnessRepeat := 7
	harnessTokens := 4096
	harnessWS := false
	harnessThinking := "medium"
	harnessCont := 5
	harnessCompact := 100_000

	hcfg := iharness.Config{
		SchemaVersion:    1,
		Thinking:         harnessThinking,
		WebSearch:        &harnessWS,
		MaxOutputTokens:  &harnessTokens,
		MaxContinuations: &harnessCont,
		Guard: iharness.GuardConfig{
			MaxSteps:          &harnessSteps,
			MaxWeightedBudget: &harnessBudget,
			MaxRepeatCalls:    &harnessRepeat,
		},
		Compaction: iharness.CompactionConfig{
			MaxContextTokens: &harnessCompact,
		},
	}

	// No explicit flags set.
	explicit := map[string]bool{}

	applyHarnessOverrides(hcfg, explicit,
		&steps, &budget, &repeat, &tokens, &ws, &thinking, &cont, &compact)

	if steps != 99 {
		t.Errorf("max-steps: want 99, got %d", steps)
	}
	if budget != 9_000_000 {
		t.Errorf("budget: want 9000000, got %f", budget)
	}
	if repeat != 7 {
		t.Errorf("max-repeat: want 7, got %d", repeat)
	}
	if tokens != 4096 {
		t.Errorf("max-tokens: want 4096, got %d", tokens)
	}
	if ws != false {
		t.Errorf("web-search: want false, got true")
	}
	if thinking != "medium" {
		t.Errorf("thinking: want 'medium', got %q", thinking)
	}
	if cont != 5 {
		t.Errorf("max-continue: want 5, got %d", cont)
	}
	if compact != 100_000 {
		t.Errorf("auto-compact: want 100000, got %d", compact)
	}
}

// TestApplyHarnessOverrides_CLIFlagWins checks that an explicit CLI flag is NOT
// overridden by the harness config.
func TestApplyHarnessOverrides_CLIFlagWins(t *testing.T) {
	steps := 77 // user passed -max-steps 77
	budget := 3_000_000.0
	repeat := 4
	tokens := 0
	ws := true
	thinking := "high" // user passed -thinking high
	cont := 2
	compact := 0

	harnessSteps := 99
	harnessBudget := 9_000_000.0
	harnessThinking := "medium"

	hcfg := iharness.Config{
		SchemaVersion: 1,
		Thinking:      harnessThinking,
		Guard: iharness.GuardConfig{
			MaxSteps:          &harnessSteps,
			MaxWeightedBudget: &harnessBudget,
		},
	}

	explicit := map[string]bool{
		"max-steps": true,
		"thinking":  true,
	}

	applyHarnessOverrides(hcfg, explicit,
		&steps, &budget, &repeat, &tokens, &ws, &thinking, &cont, &compact)

	if steps != 77 {
		t.Errorf("max-steps: CLI flag should win, want 77, got %d", steps)
	}
	if budget != 9_000_000 {
		t.Errorf("budget: harness should win when flag not explicit, want 9000000, got %f", budget)
	}
	if thinking != "high" {
		t.Errorf("thinking: CLI flag should win, want 'high', got %q", thinking)
	}
}

// TestApplyHarnessOverrides_NilPointers checks nil harness fields leave CLI defaults intact.
func TestApplyHarnessOverrides_NilPointers(t *testing.T) {
	steps := 50
	budget := 5_000_000.0
	repeat := 4
	tokens := 0
	ws := true
	thinking := ""
	cont := 2
	compact := 0

	// All harness pointer fields are nil — nothing should change.
	hcfg := iharness.Config{SchemaVersion: 1}
	explicit := map[string]bool{}

	applyHarnessOverrides(hcfg, explicit,
		&steps, &budget, &repeat, &tokens, &ws, &thinking, &cont, &compact)

	if steps != 50 || budget != 5_000_000 || repeat != 4 {
		t.Errorf("nil harness fields should not modify CLI defaults")
	}
	if thinking != "" {
		t.Errorf("empty harness thinking should not overwrite CLI default, got %q", thinking)
	}
}
