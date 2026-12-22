package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const learnHelp = "/learn [--context|--independent] [notes] | /learn --review | /learn --dismiss"

// The UI owns the controller. A worker only receives a frozen request and skill
// list. It cannot write files, issue tools or modify the conversation.
type learningController struct {
	cfg        harness.LearningConfig
	sess       *agent.Session
	catalog    *skill.Catalog
	signals    learn.Signals
	ready      *learn.Proposal
	cancel     context.CancelFunc
	generation uint64
}

type learnResult struct {
	prop  *learn.Proposal
	usage provider.NormalizedUsage
	mode  learn.Mode
	err   error
}
type autoResult struct {
	learnResult
	generation uint64
	reason     string
}

func (l *learningController) clear() {
	if l == nil {
		return
	}
	if l.cancel != nil {
		l.cancel()
	}
	l.cancel = nil
	l.generation++
	l.signals = learn.Signals{}
	l.ready = nil
}

func (l *learningController) job(ctx context.Context, snap agent.LearningSnapshot, mode learn.Mode, guidance string) func() learnResult {
	var existing []skill.Skill
	if l.catalog != nil {
		existing = l.catalog.List()
	}
	req := snap.Request
	if cap := l.cfg.MaxOutputTokens; cap != nil && (req.MaxTokens <= 0 || *cap < req.MaxTokens) {
		req.MaxTokens = *cap
	}
	return func() learnResult {
		prop, usage, err := learn.Distill(ctx, snap.Provider, req, existing, guidance, mode)
		snap.RecordUsage(usage)
		if err == nil {
			err = ctx.Err()
		}
		return learnResult{prop, usage, mode, err}
	}
}

func (l *learningController) mode() learn.Mode {
	if l.cfg.Mode == "" {
		return learn.Context
	}
	return learn.Mode(l.cfg.Mode)
}

// review consumes the existing proposal without a second provider request.
func (l *learningController) manual(ctx context.Context, args string) (func() learnResult, error) {
	args = strings.TrimSpace(args)
	mode := l.mode()
	if args == "" && l.ready != nil {
		args = "--review"
	}
	switch args {
	case "--dismiss":
		l.clear()
		return nil, nil
	case "--review":
		if l.ready == nil {
			if l.cancel != nil {
				return nil, fmt.Errorf("still learning in the background")
			}
			return nil, fmt.Errorf("no pending learning proposal")
		}
		proposal := l.ready
		l.ready = nil
		return func() learnResult { return learnResult{prop: proposal} }, nil
	}
	if l.cancel != nil || l.ready != nil {
		return nil, fmt.Errorf("automatic learning pending; use /learn --review or /learn --dismiss first")
	}
	if strings.HasPrefix(args, "--") {
		option := strings.Fields(args)[0]
		switch option {
		case "--context":
			mode = learn.Context
		case "--independent":
			mode = learn.Independent
		case "--":
		default:
			return nil, fmt.Errorf("usage: %s", learnHelp)
		}
		args = strings.TrimSpace(strings.TrimPrefix(args, option))
	}
	l.signals = learn.Signals{}
	return l.job(ctx, l.sess.LearningSnapshot(), mode, args), nil
}

// A nil turn denotes a requested compaction, before any history is folded.
func (l *learningController) automatic(ctx context.Context, turn *agent.TurnResult) func() autoResult {
	if l == nil || l.cfg.Auto == nil || !*l.cfg.Auto || l.cancel != nil || l.ready != nil {
		return nil
	}
	if turn != nil && (turn.Truncated || turn.StoppedByGuard || turn.Stats.BlockedCalls > 0 || turn.DeniedCalls > 0 || strings.TrimSpace(turn.Answer) == "") {
		l.signals = learn.Signals{}
		return nil
	}
	snap := l.sess.LearningSnapshot()
	var recent []provider.Message
	if turn != nil {
		recent = snap.Request.Messages[snap.LastTurn:]
	}
	threshold := 0
	if l.cfg.MinTools != nil {
		threshold = *l.cfg.MinTools
	}
	reason := l.signals.Observe(recent, threshold, turn == nil || snap.BeforeCompact)
	if reason == "" {
		return nil
	}
	l.signals = learn.Signals{}
	ctx, cancel := context.WithCancel(ctx)
	l.cancel = cancel
	l.generation++
	gen := l.generation
	run := l.job(ctx, snap, l.mode(), "Automatic review. Consider only new evidence since prior learning. Skip unless a future task would benefit. A tool succeeding is not evidence that the user's task succeeded. Do not infer a root cause from an unverified claim.")
	return func() autoResult { defer cancel(); return autoResult{run(), gen, reason} }
}

func learnUsage(r learnResult) string {
	u := r.usage
	return fmt.Sprintf("/learn %s · input %d · cached %d (%s) · miss %d · write %d · output %d", r.mode, u.TotalInput(), u.CacheRead, cacheHit(u), u.UncachedInput, u.CacheWrite, u.Output)
}

func (l *learningController) receive(r autoResult) string {
	if r.generation != l.generation || l.cancel == nil {
		return ""
	}
	l.cancel = nil
	line := fmt.Sprintf("RSI · %s · %s", r.reason, learnUsage(r.learnResult))
	if r.err != nil {
		return line + " · " + r.err.Error()
	}
	if r.prop == nil || r.prop.Action == "skip" {
		return line + " · skipped"
	}
	l.ready = r.prop
	return line + "\n" + r.prop.Action + " " + r.prop.SkillName + " · /learn --review or /learn --dismiss (not saved)"
}

func refreshSkills(sess *agent.Session, catalog *skill.Catalog, base string, skills []skill.Skill, prop *learn.Proposal) {
	if catalog != nil {
		catalog.Replace(skills)
	}
	if base != "" {
		sess.RefreshSkills(base+skill.FormatPromptSection(skills), prop.SkillName+": "+prop.Description)
	}
}
