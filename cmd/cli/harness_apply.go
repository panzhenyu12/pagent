package main

import (
	iharness "github.com/panzhenyu12/pagent/internal/harness"
)

// applyHarnessOverrides applies policy fields from hcfg as baseline values.
// Any flag the user passed explicitly (tracked in explicitFlags) takes precedence
// and is left unchanged. This implements the strict priority order:
//
//	explicit CLI flag > external Harness config > embedded default
func applyHarnessOverrides(
	hcfg iharness.Config,
	explicitFlags map[string]bool,
	maxSteps *int,
	budget *float64,
	maxRepeat *int,
	maxTokens *int,
	webSearch *bool,
	thinking *string,
	maxContinue *int,
	autoCompact *int,
) {
	if !explicitFlags["max-steps"] && hcfg.Guard.MaxSteps != nil {
		*maxSteps = *hcfg.Guard.MaxSteps
	}
	if !explicitFlags["budget"] && hcfg.Guard.MaxWeightedBudget != nil {
		*budget = *hcfg.Guard.MaxWeightedBudget
	}
	if !explicitFlags["max-repeat"] && hcfg.Guard.MaxRepeatCalls != nil {
		*maxRepeat = *hcfg.Guard.MaxRepeatCalls
	}
	if !explicitFlags["max-tokens"] && hcfg.MaxOutputTokens != nil {
		*maxTokens = *hcfg.MaxOutputTokens
	}
	if !explicitFlags["web-search"] && hcfg.WebSearch != nil {
		*webSearch = *hcfg.WebSearch
	}
	if !explicitFlags["thinking"] && hcfg.Thinking != "" {
		*thinking = hcfg.Thinking
	}
	if !explicitFlags["max-continue"] && hcfg.MaxContinuations != nil {
		*maxContinue = *hcfg.MaxContinuations
	}
	if !explicitFlags["auto-compact"] && hcfg.Compaction.MaxContextTokens != nil {
		*autoCompact = *hcfg.Compaction.MaxContextTokens
	}
}

// Explicit budgets (including evaluation runner caps) opt in, unless the
// caller also set the dedicated switch.
func budgetStopEnabled(cfg iharness.GuardConfig, explicit map[string]bool, flag bool) bool {
	if explicit["budget-stop"] {
		return flag
	}
	return explicit["budget"] || cfg.BudgetStop != nil && *cfg.BudgetStop
}
