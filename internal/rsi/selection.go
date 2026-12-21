package rsi

import (
	"fmt"
	"math"
	"slices"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Decision is a recommendation on one evaluation split, never authorization to
// merge. Diagnostic and held-out data may be scored but cannot win selection.
type Decision struct {
	Skill               *SkillReport      `json:"skill,omitempty"`
	Tool                *ToolReport       `json:"tool,omitempty"`
	Review              *ReviewReport     `json:"review,omitempty"`
	Comparison          PairedComparison  `json:"comparison"`
	Calibration         CalibrationResult `json:"calibration"`
	Accepted            bool              `json:"accepted"`
	Reasons             []string          `json:"reasons"`
	CriticalRegressions []string          `json:"critical_regressions,omitempty"`
	GainRegion          bool              `json:"gain_region"`
	CostLimit           float64           `json:"cost_limit"`
	Novel               bool              `json:"novel"`
	Diagnostic          bool              `json:"diagnostic"`
	ScoreFloor          float64           `json:"score_floor"`
	TokensBefore        int               `json:"tokens_before"`
	TokensAfter         int               `json:"tokens_after"`
}

type SelectionOptions struct {
	Diagnostic bool
	BestScore  float64
	Changes    Changes
	History    []Entry
}

const epsilon = 1e-10

// ComparePaired reports total gains/losses in units of one trial. The
// normalized Soft-HURT threshold q=1/N is therefore one trial here.
func decide(c PairedComparison, cal CalibrationResult, best float64, novel, diagnostic bool) Decision {
	d := Decision{Comparison: c, Calibration: cal, Novel: novel, Diagnostic: diagnostic, ScoreFloor: max(0, best-cal.Delta)}
	if c.Invalid {
		d.Reasons = []string{"eval_invalid"}
		return d
	}
	if diagnostic {
		d.Reasons = append(d.Reasons, "diagnostic_only")
	}
	// An agent failing before its first model call can appear to save 100%
	// of the budget on a hard suite. Do not reward a completely empty run.
	if c.ValidPairs > 0 && c.CandidateCost == 0 {
		d.Reasons = append(d.Reasons, "empty_candidate")
	}
	if c.CandidateScore+epsilon < d.ScoreFloor {
		d.Reasons = append(d.Reasons, "score_floor")
	}
	for _, task := range c.TaskDeltas {
		if task.Critical && task.DeltaScore <= -2.0/3+epsilon {
			d.CriticalRegressions = append(d.CriticalRegressions, task.TaskID)
		}
	}
	if len(d.CriticalRegressions) > 0 {
		d.Reasons = append(d.Reasons, "critical_regression")
	}
	if c.TotalHurt-.5*c.TotalGain >= 1-epsilon {
		d.Reasons = append(d.Reasons, "soft_hurt")
	}
	d.GainRegion = c.DeltaS > cal.Delta+epsilon
	if d.GainRegion {
		d.CostLimit = .10 + .10*c.DeltaS/cal.Quantum
		if c.DeltaC > d.CostLimit+epsilon {
			d.Reasons = append(d.Reasons, "gain_cost_limit")
		}
	} else {
		if novel {
			d.CostLimit = .10
		}
		// Strict positive utility: -5*deltaC + 0.5*novelty > 0.
		if c.DeltaC >= d.CostLimit-epsilon {
			d.Reasons = append(d.Reasons, "noise_band_cost")
		}
	}
	if len(d.Reasons) == 0 {
		d.Accepted = true
		reason := "cost_reduction"
		if d.GainRegion {
			reason = "score_gain"
		} else if c.DeltaC >= -epsilon {
			reason = "structural_exploration"
		}
		d.Reasons = []string{reason}
	}
	return d
}

func validateTrial(t TrialResult) error {
	if t.TaskID == "" || t.TrialIdx < 0 || t.SchemaVersion != TrialSchemaVersion {
		return fmt.Errorf("invalid trial identity or schema")
	}
	switch t.Validity {
	case ValidityInfraFailure, ValidityAgentError, ValidityAgentTimeout:
	case ValidityOK:
		if t.PolicyProvider == "" || t.PolicyModel == "" || t.HarnessFingerprint == "" || t.Grade.Score < 0 || t.Grade.Score > 1 || math.IsNaN(t.Grade.Score) || t.Grade.Error != "" {
			return fmt.Errorf("invalid trial policy or grade")
		}
	default:
		return fmt.Errorf("unknown validity %q", t.Validity)
	}
	u := t.Usage
	if min(u.UncachedInput, u.CacheRead, u.CacheWrite, u.Output, u.Reasoning) < 0 || u.Reasoning > u.Output ||
		math.IsNaN(t.WeightedUnits) || math.Abs(u.WeightedUnits(provider.DefaultUsageWeights())-t.WeightedUnits) > 1e-6 ||
		(t.Validity == ValidityOK && t.WeightedUnits <= 0) {
		return fmt.Errorf("missing or inconsistent token ledger")
	}
	return nil
}

func samePolicy(a, b TrialResult) bool {
	return a.PolicyProvider == b.PolicyProvider && a.PolicyModel == b.PolicyModel && a.Thinking == b.Thinking && a.Limits == b.Limits &&
		(a.Temperature == nil && b.Temperature == nil || a.Temperature != nil && b.Temperature != nil && *a.Temperature == *b.Temperature)
}

func trialOrder(a, b TrialResult) int {
	if a.TaskID < b.TaskID {
		return -1
	}
	if a.TaskID > b.TaskID {
		return 1
	}
	return a.TrialIdx - b.TrialIdx
}

// Select re-calibrates on precisely the surviving incumbent rows, sorted so
// JSONL order cannot change the seeded bootstrap. Missing records are not
// infrastructure failures: a failed request must have an explicit row.
func Select(incumbent, candidate []TrialResult, opt SelectionOptions) (Decision, error) {
	if opt.BestScore < 0 || opt.BestScore > 1 || math.IsNaN(opt.BestScore) {
		return Decision{}, fmt.Errorf("invalid best score")
	}
	a, b := slices.Clone(incumbent), slices.Clone(candidate)
	if len(a) != len(b) || len(a) == 0 {
		return Decision{}, fmt.Errorf("expected two complete nonempty arms")
	}
	slices.SortFunc(a, trialOrder)
	slices.SortFunc(b, trialOrder)
	var control []TrialResult
	var before, after int
	for i, x := range a {
		y := b[i]
		opt.Diagnostic = opt.Diagnostic || x.Diagnostic || y.Diagnostic
		if trialOrder(x, y) != 0 || (i > 0 && trialOrder(a[i-1], x) == 0) {
			return Decision{}, fmt.Errorf("duplicate or unpaired trial %s#%d", x.TaskID, x.TrialIdx)
		}
		for _, r := range []TrialResult{x, y} {
			if err := validateTrial(r); err != nil {
				return Decision{}, fmt.Errorf("%s#%d: %w", r.TaskID, r.TrialIdx, err)
			}
		}
		if x.FixtureHash != y.FixtureHash || x.TaskFingerprint != y.TaskFingerprint || x.Critical != y.Critical || x.ToolFree != y.ToolFree ||
			i > 0 && x.TaskID == a[i-1].TaskID && (x.Critical != a[i-1].Critical || x.FixtureHash != a[i-1].FixtureHash || x.TaskFingerprint != a[i-1].TaskFingerprint || x.ToolFree != a[i-1].ToolFree) {
			return Decision{}, fmt.Errorf("inconsistent task or fixture: %s", x.TaskID)
		}
		if x.Validity == ValidityInfraFailure || y.Validity == ValidityInfraFailure {
			continue
		}
		if !samePolicy(x, y) || len(control) > 0 && !samePolicy(x, control[0]) ||
			x.HarnessFingerprint != a[0].HarnessFingerprint || y.HarnessFingerprint != b[0].HarnessFingerprint ||
			x.HarnessCommit != a[0].HarnessCommit || y.HarnessCommit != b[0].HarnessCommit {
			return Decision{}, fmt.Errorf("inconsistent policy or mixed harnesses: %s", x.TaskID)
		}
		control = append(control, x)
		before += x.Usage.TotalTokens()
		after += y.Usage.TotalTokens()
	}
	c := ComparePaired(a, b, .15)
	cal, err := Calibrate(control, DefaultCalibrateZ, DefaultCalibrateResamples, DefaultCalibrateSeed)
	if err != nil {
		c.Invalid = true
		c.InvalidReason = err.Error()
	}
	if c.Invalid {
		return decide(c, cal, 0, false, opt.Diagnostic), nil
	}
	if c.IncumbentCost <= 0 {
		return Decision{}, fmt.Errorf("zero baseline cost")
	}
	d := decide(c, cal, max(c.IncumbentScore, opt.BestScore), opt.Changes.Novel(opt.History), opt.Diagnostic)
	d.TokensBefore, d.TokensAfter = before, after
	return d, nil
}
