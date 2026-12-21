package rsi

import "math"

// EditBudget uses zero-based steps. Subtract only a rounding tolerance at
// integer boundaries (e.g. cos(pi/2)) before applying the ceiling.
func EditBudget(step, total, low, high int) int {
	if total <= 0 || step >= total || high <= low {
		return low
	}
	if step <= 0 {
		return high
	}
	return low + int(math.Ceil(float64(high-low)*(1+math.Cos(math.Pi*float64(step)/float64(total)))/2-epsilon))
}

type Schedule struct {
	Completed int      `json:"completed"`
	Budget    int      `json:"edit_budget"`
	Refresh   bool     `json:"refresh_incumbent"`
	Stalled   bool     `json:"stalled"`
	Explore   bool     `json:"explore"`
	Untried   []string `json:"untried"`
	Prune     []string `json:"prune"`
	BestScore float64  `json:"best_score"`
}

func NextRound(history []Entry, total int) Schedule {
	var s Schedule
	tried, failed := map[string]bool{}, map[string]int{}
	consecutive := 0
	lastSuite := ""
	for _, e := range history {
		if e.Diagnostic || e.Decision.Comparison.Invalid {
			continue
		}
		if s.Completed%3 == 0 || lastSuite != e.Suite {
			s.BestScore = e.Decision.Comparison.IncumbentScore
		}
		lastSuite = e.Suite
		s.Completed++
		if e.Decision.Accepted {
			s.BestScore = max(s.BestScore, e.Decision.Comparison.CandidateScore)
			consecutive = 0
		} else {
			consecutive++
		}
		for _, name := range e.Changes.Components {
			tried[name] = true
			if e.Decision.Accepted {
				failed[name] = 0
			} else {
				failed[name]++
			}
		}
	}
	for _, name := range components() {
		if !tried[name] {
			s.Untried = append(s.Untried, name)
		}
		if failed[name] >= 3 {
			s.Prune = append(s.Prune, name)
		}
	}
	s.Refresh = s.Completed > 0 && s.Completed%3 == 0
	// Only the next measured incumbent may reset the floor.
	if s.Refresh {
		s.BestScore = 0
	}
	s.Stalled = consecutive >= 3
	s.Explore = s.Stalled && len(s.Untried) > 0 && s.Completed+1 <= 2*total/3
	if s.Completed < total {
		s.Budget = EditBudget(s.Completed, total-1, 1, 3)
	}
	return s
}
