//go:build experiments

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/panzhenyu12/pagent/internal/experience"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

// Only the opt-in experiment binary links the benchmark-specific checks.
var (
	reviewDev = flag.Bool("review-dev", false, "one development recheck for explicit Verify: commands, keeping the existing approval policy")
	verifyCSV = flag.Bool("verify-outcomes", false, "check unordered CSV results locally and fill bounded page gaps (requires on-demand review)")
	journal   = flag.String("experience", "", "trusted local journal with a confirmed active conflict check")
	onDemand  = flag.Bool("review-on-demand", false, "review once only when this turn lacks evidence (uses model if triggered)")
)

func resolveExperiments(selfReview *bool, reviewRule *string) (sessionFactory, bool) {
	var conflictGate string
	if *journal != "" {
		if *selfReview || *onDemand || *reviewRule != "" {
			fmt.Fprintln(os.Stderr, "-experience cannot override another review")
			os.Exit(2)
		}
		rule, err := experience.ActiveRule(*journal)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		*reviewRule = rule.Rule
		conflictGate = "rows"
		if rule.CheckContract {
			conflictGate = "contract"
		}
		if rule.CheckOutcomes {
			conflictGate = "outcomes"
		}
		if rule.CheckPages {
			conflictGate = "outcome-pages"
		}
		if rule.CheckFilters {
			conflictGate = "filtered"
		}
		*onDemand = true
	}
	if *reviewDev && (*selfReview || *onDemand) {
		fmt.Fprintln(os.Stderr, "-review-dev cannot be combined with another review")
		os.Exit(2)
	}
	if *verifyCSV {
		if !*onDemand || (*journal != "" && (conflictGate != "outcome-pages" || !strings.Contains(*reviewRule, review.OutcomeEvidence))) {
			fmt.Fprintln(os.Stderr, "-verify-outcomes requires -review-on-demand or an active located experience")
			os.Exit(2)
		}
		conflictGate = "outcome-pages"
		if !strings.Contains(*reviewRule, review.OutcomeEvidence) {
			*reviewRule = strings.TrimSpace(*reviewRule + " " + review.OutcomeEvidence)
		}
	}
	if *selfReview && *onDemand {
		fmt.Fprintln(os.Stderr, "choose either -self-review or -review-on-demand")
		os.Exit(2)
	}

	if *onDemand && strings.TrimSpace(*reviewRule) == "" {
		*reviewRule = review.EvidenceRule
	}
	*selfReview = *selfReview || *onDemand
	return (review.Options{ReviewDevelopment: *reviewDev, VerifyOutcomes: *verifyCSV, ReviewOnDemand: *onDemand, ConflictGate: conflictGate}).NewSession, *reviewDev
}
