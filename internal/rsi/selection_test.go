package rsi

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func sample(id string, i int, score float64, cost int) TrialResult {
	return TrialResult{TaskID: id, TrialIdx: i, SchemaVersion: 1, HarnessFingerprint: "h", PolicyModel: "stub-model", PolicyProvider: "stub", Validity: ValidityOK,
		Usage: provider.NormalizedUsage{UncachedInput: cost}, WeightedUnits: float64(cost), Grade: GradeResult{Passed: score == 1, Score: score}}
}
func TestSelectionBoundaries(t *testing.T) {
	cal := CalibrationResult{Quantum: 1.0 / 20, Delta: .1}
	for _, tc := range []struct {
		name        string
		gain, cost  float64
		novel, pass bool
		reason      string
	}{
		{"on noise threshold", .1, 0, false, false, "noise_band_cost"},
		{"real gain at cap", .15, .4, false, true, "score_gain"},
		{"cost over cap", .15, .401, false, false, "gain_cost_limit"},
		{"prune", 0, -.002, false, true, "cost_reduction"},
		{"explore", 0, .099, true, true, "structural_exploration"},
		{"strict utility", 0, .10, true, false, "noise_band_cost"},
		{"below floor", -.11, -.5, false, false, "score_floor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decide(PairedComparison{DeltaS: tc.gain, DeltaC: tc.cost, CandidateScore: .6 + tc.gain}, cal, .6, tc.novel, false)
			if d.Accepted != tc.pass || !slices.Contains(d.Reasons, tc.reason) {
				t.Fatal(d)
			}
		})
	}
	c := PairedComparison{CandidateScore: .8, DeltaS: .2, TotalHurt: 2, TotalGain: 2, TaskDeltas: []TaskDelta{{TaskID: "critical", Critical: true, DeltaScore: -2.0 / 3}}}
	d := decide(c, cal, .6, false, false)
	if !slices.Equal(d.Reasons, []string{"critical_regression", "soft_hurt"}) {
		t.Fatal(d)
	}
	c.TotalGain = 6
	if d := decide(c, cal, .6, false, false); !slices.Equal(d.Reasons, []string{"critical_regression"}) {
		t.Fatal(d)
	}
	c.TaskDeltas[0].DeltaScore = -1.0 / 3
	if d := decide(c, cal, .6, false, false); !d.Accepted {
		t.Fatal(d)
	}
}
func TestSelectionValidationAndPairing(t *testing.T) {
	if validateTrial(TrialResult{}) == nil {
		t.Fatal("empty trial")
	}
	infra := sample("x", 0, 0, 0)
	infra.Validity = ValidityInfraFailure
	if d, err := Select([]TrialResult{infra}, []TrialResult{infra}, SelectionOptions{}); err != nil || !d.Comparison.Invalid || d.Accepted {
		t.Fatal(d, err)
	}
	if c, err := Calibrate([]TrialResult{sample("x", 0, 1, 1)}, 0, 0, 42); err != nil || c.Delta != 1.5 || sampleStdDev(nil) != 0 {
		t.Fatal(c, err)
	}
	var a, b []TrialResult
	for i := 0; i < 10; i++ {
		a = append(a, sample("x", i, 0, 100))
		b = append(b, sample("x", i, 1, 99))
	}
	a[0].Grade = GradeResult{Passed: true, Score: 1}
	b[0].Validity = ValidityInfraFailure
	b[1].Validity = ValidityAgentTimeout
	b[2].Validity = ValidityAgentError
	got, err := Select(a, b, SelectionOptions{})
	if err != nil || !got.Accepted || got.Calibration.PassRate != 0 || got.Calibration.ValidTrials != 9 || got.Comparison.TotalGain != 7 || got.TokensBefore != 900 {
		t.Fatal(got, err)
	}
	slices.Reverse(a)
	if other, err := Select(a, b, SelectionOptions{}); err != nil || !reflect.DeepEqual(got, other) {
		t.Fatal(other, err)
	}
	b[3].Validity = ValidityInfraFailure
	if d, err := Select(a, b, SelectionOptions{}); err != nil || !d.Comparison.Invalid || d.Accepted {
		t.Fatal(d, err)
	}
	b[3].Validity = ValidityOK
	b[3].Diagnostic = true
	if d, err := Select(a, b, SelectionOptions{}); err != nil || d.Accepted || !slices.Contains(d.Reasons, "diagnostic_only") {
		t.Fatal(d, err)
	}
	for _, mutate := range []func(*TrialResult){
		func(r *TrialResult) { r.TrialIdx = 9 }, func(r *TrialResult) { r.TaskID = "" },
		func(r *TrialResult) { r.FixtureHash = "other" }, func(r *TrialResult) { r.Thinking = "high" },
		func(r *TrialResult) { r.PolicyModel = "other" }, func(r *TrialResult) { r.Critical = true },
		func(r *TrialResult) { r.Usage.Output = 100 }, func(r *TrialResult) { r.Usage.CacheWrite = -2 },
		func(r *TrialResult) { r.WeightedUnits = math.NaN() }, func(r *TrialResult) { r.Grade.Score = 2 },
		func(r *TrialResult) { r.Validity = "oops" }, func(r *TrialResult) { r.TaskFingerprint = "other" },
	} {
		x := slices.Clone(b)
		mutate(&x[4])
		if _, err := Select(a, x, SelectionOptions{}); err == nil {
			t.Fatal("invalid comparison accepted", x[4])
		}
	}
	if _, err := Select(nil, nil, SelectionOptions{}); err == nil {
		t.Fatal("empty")
	}
	if _, err := Select(a, b, SelectionOptions{BestScore: 2}); err == nil {
		t.Fatal("best score")
	}
	a[0].Validity = ValidityAgentError
	a[0].Usage = provider.NormalizedUsage{}
	a[0].WeightedUnits = 0
	if _, err := Select(a[:1], b[9:], SelectionOptions{}); err == nil {
		t.Fatal("zero baseline")
	}
	if d, err := Select([]TrialResult{sample("x", 9, 0, 5)}, a[:1], SelectionOptions{}); err != nil || d.Accepted || !slices.Contains(d.Reasons, "empty_candidate") {
		t.Fatal(d, err)
	}
}
func TestThreeRoundsOnRecordedPairs(t *testing.T) {
	raw, err := os.ReadFile("../../eval/experiments/m3a/pairs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string][][]json.RawMessage
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	count := 0
	for name, rows := range cases {
		count += len(rows)
		t.Run(name, func(t *testing.T) {
			var arms [2][]TrialResult
			for _, row := range rows {
				var id string
				var index int
				if len(row) != 4 || json.Unmarshal(row[0], &id) != nil || json.Unmarshal(row[1], &index) != nil {
					t.Fatal("bad pair")
				}
				for j := range arms {
					var v [5]int
					if err := json.Unmarshal(row[2+j], &v); err != nil {
						t.Fatal(err)
					}
					r := sample(id, index, float64(v[0]), v[1])
					r.Usage.CacheRead = v[2]
					r.Usage.CacheWrite = v[3]
					r.Usage.Output = v[4]
					r.WeightedUnits = r.Usage.WeightedUnits(provider.DefaultUsageWeights())
					arms[j] = append(arms[j], r)
				}
			}
			audit := strings.HasSuffix(name, "replay") || strings.HasSuffix(name, "temporal")
			d, err := Select(arms[0], arms[1], SelectionOptions{Diagnostic: audit})
			if err != nil || d.Accepted != (name == "02") || d.Comparison.ValidPairs != len(rows) {
				t.Fatal(d, err)
			}
			if name == "02" && (d.Comparison.TotalGain != 10 || d.Comparison.TotalHurt != 2 || math.Abs(d.Calibration.Delta-.1459) > .0001 || d.TokensBefore != 682750 || d.TokensAfter != 671033) {
				t.Fatal(d)
			}
			if name == "03-selective-replay" && !slices.Equal(d.Reasons, []string{"diagnostic_only"}) {
				t.Fatal(d)
			}
		})
	}
	if count != 153 || len(cases) != 10 {
		t.Fatal(count)
	}
}
func TestScheduleAndAttribution(t *testing.T) {
	a, b := sample("x", 1, 0, 100), sample("x", 0, 1, 100)
	u1, c1 := Evidence([]TrialResult{a, b})
	u2, c2 := Evidence([]TrialResult{b, a})
	if u1 != u2 || c1 != c2 {
		t.Fatal("unstable suite digest")
	}
	a.DurationMs = 5
	u2, c2 = Evidence([]TrialResult{a, b})
	if u1 != u2 || c1 == c2 {
		t.Fatal("failed to distinguish rerun")
	}
	if EditBudget(0, 10, 1, 3) != 3 || EditBudget(5, 10, 1, 3) != 2 || EditBudget(10, 10, 1, 3) != 1 {
		t.Fatal("annealing")
	}
	e := Entry{ID: "1", Changes: Changes{Components: []string{"prompt"}, Added: []string{"BeforeComplete"}}, Predicted: []string{"a"}}
	e.Decision.Comparison.TaskDeltas = []TaskDelta{{TaskID: "a", DeltaScore: .5}, {TaskID: "b", DeltaScore: -.5}}
	e = Attribute(e)
	if !slices.Equal(e.Hit, []string{"a"}) || !slices.Equal(e.Unexpected, []string{"b"}) {
		t.Fatal(e)
	}
	log := []Entry{e, e, e, {Diagnostic: true}}
	s := NextRound(log, 12)
	if !s.Refresh || !s.Explore || !s.Stalled || !slices.Equal(s.Prune, []string{"prompt"}) || e.Changes.Novel(log) || !e.Changes.Novel(nil) {
		t.Fatal(s)
	}
	e.Decision.Accepted = true
	e.Decision.Comparison.CandidateScore = .9
	if n := NextRound(append(log, e), 5); n.Stalled || n.Budget != 1 || len(n.Prune) > 0 || n.BestScore != .9 {
		t.Fatal(n)
	}
	path := filepath.Join(t.TempDir(), "history.jsonl")
	if err := Record(path, e, 0); err != nil {
		t.Fatal(err)
	}
	if Record(path, e, 0) == nil || Record(path, e, 1) == nil {
		t.Fatal("duplicate or stale decision")
	}
	saved, err := History(path)
	if err != nil || !reflect.DeepEqual(saved, []Entry{e}) {
		t.Fatal(saved, err)
	}
}
func TestReevaluateOnlyInfrastructure(t *testing.T) {
	p := &evalStubProvider{}
	cfg := RunConfig{Tasks: []TaskSpec{{ID: "answer", Prompt: "question", ToolFree: true, Grader: GraderSpec{AnswerRegex: []string{"42"}}}}, TrialsPerTask: 3, PolicyModel: p.Model(), PolicyProvider: p.Name(), ProviderFactory: func(context.Context) (provider.Provider, error) { return p, nil }, OutDir: t.TempDir()}
	rows, err := RunEval(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	rows[0].Validity = ValidityInfraFailure
	rows[1].Validity = ValidityAgentError
	cfg.OutDir = t.TempDir()
	cfg.Retry = rows
	next, err := RunEval(context.Background(), cfg)
	if err != nil || p.calls != 4 || !next[0].Grade.Passed || next[0].TracePath == rows[0].TracePath || !reflect.DeepEqual(next[1:], rows[1:]) {
		t.Fatal(next, err)
	}
	for _, modify := range []func(*TrialResult){
		func(r *TrialResult) { r.TrialIdx = 0 },
		func(r *TrialResult) { r.HarnessCommit = "other" },
		func(r *TrialResult) { r.Thinking = "off" },
		func(r *TrialResult) { r.Limits = "" },
		func(r *TrialResult) { r.Usage.Output = -1 },
	} {
		cfg.OutDir = t.TempDir()
		cfg.Retry = slices.Clone(rows)
		modify(&cfg.Retry[1])
		if _, err := RunEval(context.Background(), cfg); err == nil || p.calls != 4 {
			t.Fatal("mismatched trial")
		}
	}
	cfg.Retry = rows
	cfg.Tasks[0].Prompt = "different"
	cfg.OutDir = t.TempDir()
	if _, err := RunEval(context.Background(), cfg); err == nil || p.calls != 4 {
		t.Fatal("changed task")
	}
}
