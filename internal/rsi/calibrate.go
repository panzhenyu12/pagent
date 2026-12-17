package rsi

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
)

const (
	DefaultCalibrateZ         = 1.8
	DefaultCalibrateResamples = 2000
	DefaultCalibrateSeed      = int64(42)
	TargetPassRateMin         = 0.25
	TargetPassRateMax         = 0.75
)

// CalibrationResult holds the small-sample within-task trial bootstrap noise
// calibration outputs defined in docs/RSI_DESIGN.md §4.1.
type CalibrationResult struct {
	Tasks        int     `json:"tasks"`
	TotalTrials  int     `json:"total_trials"`
	ValidTrials  int     `json:"valid_trials"`
	Quantum      float64 `json:"quantum"`
	PassRate     float64 `json:"pass_rate"`
	SEWithin     float64 `json:"se_within"`
	SDNullWithin float64 `json:"sd_null_within"`
	Z            float64 `json:"z"`
	Delta        float64 `json:"delta"`
	InTargetBand bool    `json:"in_target_band"`
	Resamples    int     `json:"resamples"`
	Seed         int64   `json:"seed"`
}

// Calibrate computes the small-sample noise band delta using Within-task Trial
// Bootstrap (aligned with google-research/rrsi/rrsi/calibrate.py:55 and
// docs/RSI_DESIGN.md §4.1):
//
//   - For each bootstrap draw, resample each task's valid trial scores with
//     replacement and compute the overall mean score.
//   - se_within = sample stddev across bootstrap means.
//   - sd_null_within = sqrt(2) * se_within.
//   - q = 1 / valid_trials.
//   - delta = max(z * sd_null_within, 1.5 * q).
func Calibrate(trials []TrialResult, z float64, resamples int, seed int64) (CalibrationResult, error) {
	if z <= 0 {
		z = DefaultCalibrateZ
	}
	if resamples <= 0 {
		resamples = DefaultCalibrateResamples
	}

	byTask := make(map[string][]float64)
	validCount := 0
	totalScore := 0.0
	for _, tr := range trials {
		if tr.Validity == ValidityInfraFailure {
			continue
		}
		sc := tr.EffectiveScore()
		byTask[tr.TaskID] = append(byTask[tr.TaskID], sc)
		validCount++
		totalScore += sc
	}
	if validCount == 0 || len(byTask) == 0 {
		return CalibrationResult{}, fmt.Errorf("calibrate: no valid trials to calibrate")
	}

	taskIDs := make([]string, 0, len(byTask))
	for id := range byTask {
		taskIDs = append(taskIDs, id)
	}
	sort.Strings(taskIDs)

	rng := rand.New(rand.NewSource(seed))
	means := make([]float64, resamples)
	for b := 0; b < resamples; b++ {
		drawSum := 0.0
		for _, id := range taskIDs {
			scores := byTask[id]
			k := len(scores)
			for i := 0; i < k; i++ {
				drawSum += scores[rng.Intn(k)]
			}
		}
		means[b] = drawSum / float64(validCount)
	}

	seWithin := sampleStdDev(means)
	sdNullWithin := math.Sqrt2 * seWithin
	quantum := 1.0 / float64(validCount)
	delta := math.Max(z*sdNullWithin, 1.5*quantum)
	passRate := totalScore / float64(validCount)

	return CalibrationResult{
		Tasks:        len(taskIDs),
		TotalTrials:  len(trials),
		ValidTrials:  validCount,
		Quantum:      quantum,
		PassRate:     passRate,
		SEWithin:     seWithin,
		SDNullWithin: sdNullWithin,
		Z:            z,
		Delta:        delta,
		InTargetBand: passRate >= TargetPassRateMin && passRate <= TargetPassRateMax,
		Resamples:    resamples,
		Seed:         seed,
	}, nil
}

func sampleStdDev(xs []float64) float64 {
	n := len(xs)
	if n < 2 {
		return 0
	}
	sum := 0.0
	for _, x := range xs {
		sum += x
	}
	mean := sum / float64(n)
	var sq float64
	for _, x := range xs {
		d := x - mean
		sq += d * d
	}
	return math.Sqrt(sq / float64(n-1))
}
