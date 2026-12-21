package rsi

import (
	"fmt"
	"sort"
)

// TaskSummary aggregates evaluation outcomes for one task across its trials.
type TaskSummary struct {
	TaskID            string  `json:"task_id"`
	Critical          bool    `json:"critical,omitempty"`
	TotalTrials       int     `json:"total_trials"`
	ValidTrials       int     `json:"valid_trials"`
	InfraFailures     int     `json:"infra_failures"`
	PassedTrials      int     `json:"passed_trials"`
	PassRate          float64 `json:"pass_rate"`
	MeanWeightedUnits float64 `json:"mean_weighted_units"`
}

// EvalSummary aggregates evaluation metrics across an entire trial set.
// Per RSI_DESIGN.md §4.3:
//   - ValidityInfraFailure is excluded from denominator (tracked in MissingFraction).
//   - ValidityAgentTimeout / ValidityAgentError count as 0.0 in the denominator.
type EvalSummary struct {
	TotalTrials       int                    `json:"total_trials"`
	ValidTrials       int                    `json:"valid_trials"`
	InfraFailures     int                    `json:"infra_failures"`
	AgentTimeouts     int                    `json:"agent_timeouts"`
	AgentErrors       int                    `json:"agent_errors"`
	PassedTrials      int                    `json:"passed_trials"`
	PassRate          float64                `json:"pass_rate"`
	MeanWeightedUnits float64                `json:"mean_weighted_units"`
	MissingFraction   float64                `json:"missing_fraction"`
	PerTask           map[string]TaskSummary `json:"per_task"`
}

// Summarize aggregates a slice of TrialResult records into EvalSummary.
func Summarize(trials []TrialResult) EvalSummary {
	summary := EvalSummary{
		TotalTrials: len(trials),
		PerTask:     make(map[string]TaskSummary),
	}
	if len(trials) == 0 {
		return summary
	}

	var scoreSum, costSum float64
	type taskAcc struct {
		ts       TaskSummary
		scoreSum float64
		costSum  float64
	}
	byTask := make(map[string]*taskAcc)

	for _, tr := range trials {
		acc, ok := byTask[tr.TaskID]
		if !ok {
			acc = &taskAcc{ts: TaskSummary{TaskID: tr.TaskID, Critical: tr.Critical}}
			byTask[tr.TaskID] = acc
		}
		acc.ts.TotalTrials++
		if tr.Critical {
			acc.ts.Critical = true
		}

		switch tr.Validity {
		case ValidityInfraFailure:
			summary.InfraFailures++
			acc.ts.InfraFailures++
			continue
		case ValidityAgentTimeout:
			summary.AgentTimeouts++
		case ValidityAgentError:
			summary.AgentErrors++
		}

		summary.ValidTrials++
		acc.ts.ValidTrials++
		sc := tr.EffectiveScore()
		scoreSum += sc
		acc.scoreSum += sc
		costSum += tr.WeightedUnits
		acc.costSum += tr.WeightedUnits
		if tr.Validity == ValidityOK && tr.Grade.Passed {
			summary.PassedTrials++
			acc.ts.PassedTrials++
		}
	}

	if summary.TotalTrials > 0 {
		summary.MissingFraction = float64(summary.InfraFailures) / float64(summary.TotalTrials)
	}
	if summary.ValidTrials > 0 {
		summary.PassRate = scoreSum / float64(summary.ValidTrials)
		summary.MeanWeightedUnits = costSum / float64(summary.ValidTrials)
	}
	for id, acc := range byTask {
		if acc.ts.ValidTrials > 0 {
			acc.ts.PassRate = acc.scoreSum / float64(acc.ts.ValidTrials)
			acc.ts.MeanWeightedUnits = acc.costSum / float64(acc.ts.ValidTrials)
		}
		summary.PerTask[id] = acc.ts
	}
	return summary
}

// TaskDelta summarizes paired incumbent vs candidate score change on one task.
type TaskDelta struct {
	TaskID         string  `json:"task_id"`
	Critical       bool    `json:"critical,omitempty"`
	PairedTrials   int     `json:"paired_trials"`
	IncumbentScore float64 `json:"incumbent_score"`
	CandidateScore float64 `json:"candidate_score"`
	DeltaScore     float64 `json:"delta_score"`
}

// PairedComparison records complete-case paired evaluation between incumbent and candidate.
type PairedComparison struct {
	TotalPairs      int         `json:"total_pairs"`
	ValidPairs      int         `json:"valid_pairs"`
	DroppedPairs    int         `json:"dropped_pairs"`
	MissingFraction float64     `json:"missing_fraction"`
	Invalid         bool        `json:"invalid"`
	InvalidReason   string      `json:"invalid_reason,omitempty"`
	IncumbentScore  float64     `json:"incumbent_score"`
	CandidateScore  float64     `json:"candidate_score"`
	DeltaS          float64     `json:"delta_s"`
	IncumbentCost   float64     `json:"incumbent_cost"`
	CandidateCost   float64     `json:"candidate_cost"`
	DeltaC          float64     `json:"delta_c"` // relative cost change (C' - C) / C
	TotalGain       float64     `json:"total_gain"`
	TotalHurt       float64     `json:"total_hurt"`
	TaskDeltas      []TaskDelta `json:"task_deltas"`
}

// ComparePaired aligns incumbent and candidate trials by (TaskID, TrialIdx) and
// applies complete-case exclusion for ValidityInfraFailure pairs.
func ComparePaired(incumbent, candidate []TrialResult, maxMissingFrac float64) PairedComparison {
	if maxMissingFrac <= 0 {
		maxMissingFrac = 0.15
	}
	type pairKey struct {
		taskID   string
		trialIdx int
	}
	incMap := make(map[pairKey]TrialResult, len(incumbent))
	for _, r := range incumbent {
		key := pairKey{r.TaskID, r.TrialIdx}
		if _, found := incMap[key]; found {
			return PairedComparison{Invalid: true, InvalidReason: fmt.Sprintf("duplicate incumbent trial %s#%d", key.taskID, key.trialIdx)}
		}
		incMap[key] = r
	}
	candMap := make(map[pairKey]TrialResult, len(candidate))
	for _, r := range candidate {
		key := pairKey{r.TaskID, r.TrialIdx}
		if _, found := candMap[key]; found {
			return PairedComparison{Invalid: true, InvalidReason: fmt.Sprintf("duplicate candidate trial %s#%d", key.taskID, key.trialIdx)}
		}
		candMap[key] = r
	}

	keys := make([]pairKey, 0, len(incMap))
	seen := make(map[pairKey]struct{}, len(incMap))
	for k := range incMap {
		keys = append(keys, k)
		seen[k] = struct{}{}
	}
	for k := range candMap {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].taskID != keys[j].taskID {
			return keys[i].taskID < keys[j].taskID
		}
		return keys[i].trialIdx < keys[j].trialIdx
	})

	out := PairedComparison{TotalPairs: len(keys)}
	if len(keys) == 0 {
		out.Invalid = true
		out.InvalidReason = "no trial pairs to compare"
		return out
	}

	type tAcc struct {
		critical bool
		n        int
		incSum   float64
		candSum  float64
	}
	perTask := make(map[string]*tAcc)
	var incScoreSum, candScoreSum, incCostSum, candCostSum float64

	for _, k := range keys {
		inc, okInc := incMap[k]
		cand, okCand := candMap[k]
		if !okInc || !okCand || inc.Validity == ValidityInfraFailure || cand.Validity == ValidityInfraFailure {
			out.DroppedPairs++
			continue
		}
		out.ValidPairs++
		incS := inc.EffectiveScore()
		candS := cand.EffectiveScore()
		incScoreSum += incS
		candScoreSum += candS
		incCostSum += inc.WeightedUnits
		candCostSum += cand.WeightedUnits

		if candS > incS {
			out.TotalGain += candS - incS
		} else if incS > candS {
			out.TotalHurt += incS - candS
		}

		acc, ok := perTask[k.taskID]
		if !ok {
			acc = &tAcc{critical: inc.Critical || cand.Critical}
			perTask[k.taskID] = acc
		}
		acc.n++
		acc.critical = acc.critical || inc.Critical || cand.Critical
		acc.incSum += incS
		acc.candSum += candS
	}

	out.MissingFraction = float64(out.DroppedPairs) / float64(out.TotalPairs)
	if out.ValidPairs == 0 {
		out.Invalid = true
		out.InvalidReason = "zero valid pairs after complete-case filtering"
		return out
	}
	if out.MissingFraction > maxMissingFrac {
		out.Invalid = true
		out.InvalidReason = fmt.Sprintf("missing fraction %.3f exceeds limit %.3f", out.MissingFraction, maxMissingFrac)
	}

	out.IncumbentScore = incScoreSum / float64(out.ValidPairs)
	out.CandidateScore = candScoreSum / float64(out.ValidPairs)
	out.DeltaS = out.CandidateScore - out.IncumbentScore
	out.IncumbentCost = incCostSum / float64(out.ValidPairs)
	out.CandidateCost = candCostSum / float64(out.ValidPairs)
	if out.IncumbentCost > 0 {
		out.DeltaC = (out.CandidateCost - out.IncumbentCost) / out.IncumbentCost
	}

	taskIDs := make([]string, 0, len(perTask))
	for id := range perTask {
		taskIDs = append(taskIDs, id)
	}
	sort.Strings(taskIDs)
	for _, id := range taskIDs {
		acc := perTask[id]
		incMean := acc.incSum / float64(acc.n)
		candMean := acc.candSum / float64(acc.n)
		out.TaskDeltas = append(out.TaskDeltas, TaskDelta{
			TaskID:         id,
			Critical:       acc.critical,
			PairedTrials:   acc.n,
			IncumbentScore: incMean,
			CandidateScore: candMean,
			DeltaScore:     candMean - incMean,
		})
	}
	return out
}
