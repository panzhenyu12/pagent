// Package review contains the opt-in checks used by the original paired trials.
package review

import (
	"context"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type Options struct {
	ReviewDevelopment, ReviewOnDemand, VerifyOutcomes bool
	ConflictGate                                      string
}

func (o Options) NewSession(cfg agent.SessionConfig) (*agent.Session, error) {
	note := strings.TrimSpace(cfg.SelfReviewPrompt)
	if o.ReviewDevelopment {
		if o.ReviewOnDemand || note != "" || cfg.OnDelta != nil {
			return nil, fmt.Errorf("development review requires a separate non-streamed turn")
		}
		cfg.ReviewAdvice = func(prompt, _, _ string, h []provider.Message, left, bounces int) string {
			if bounces == 0 && left >= 2 {
				return DevelopmentEvidence(prompt, h).Advice()
			}
			return ""
		}
		cfg.CheckDraft = func(_ context.Context, prompt, answer string, h []provider.Message, left int, reviewed, stopping bool) (agent.OutcomeCheck, agent.OriginSubtype) {
			if (reviewed || stopping || left < 2) && unsupportedDevPass(prompt, answer, h) {
				return agent.OutcomeCheck{Answer: devUnverified, Changed: true}, agent.SubtypeDevCheck
			}
			return agent.OutcomeCheck{}, ""
		}
	}
	gate := o.ConflictGate
	if gate != "" && (!o.ReviewOnDemand || note == "" || gate != "rows" && gate != "contract" && gate != "filtered" && gate != "outcomes" && gate != "outcome-pages") {
		return nil, fmt.Errorf("conflict review requires on-demand guidance")
	}
	if o.VerifyOutcomes {
		if gate != "outcome-pages" || !strings.Contains(note, OutcomeEvidence) || cfg.OnDelta != nil {
			return nil, fmt.Errorf("outcome verification requires a non-streamed on-demand located review")
		}
		timeout := cfg.ToolTimeout
		if timeout <= 0 {
			timeout = agent.DefaultToolTimeout
		}
		cfg.CheckDraft = func(ctx context.Context, prompt, answer string, h []provider.Message, left int, reviewed, stopping bool) (agent.OutcomeCheck, agent.OriginSubtype) {
			if stopping {
				return agent.OutcomeCheck{}, ""
			}
			var check OutcomeCheck
			if !reviewed && len(ReviewTriggers(gate, prompt, answer, h)) > 0 {
				check = CheckBeforeReview(ctx, prompt, answer, h, left)
			} else {
				local, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				check = VerifyOutcomes(local, prompt, answer, h, cfg.Registry)
			}
			return agent.OutcomeCheck(check), agent.SubtypeOutcomeCheck
		}
	}
	if o.ReviewOnDemand && note == "" {
		cfg.SelfReviewPrompt = agent.ReviewPrompt(EvidenceRule)
	}
	if o.ReviewOnDemand || strings.Contains(note, OutcomeEvidence) {
		cfg.ReviewAdvice = func(prompt, answer, note string, h []provider.Message, _, bounces int) string {
			if bounces != 0 || o.ReviewOnDemand && len(ReviewTriggers(gate, prompt, answer, h)) == 0 {
				return ""
			}
			if strings.Contains(note, OutcomeEvidence) {
				return OutcomeReview(note, prompt, answer, h)
			}
			return note
		}
	}
	return agent.NewSession(cfg)
}
