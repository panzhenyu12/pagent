package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const learnHelp = "/learn [--context|--independent] [notes] | /learn --review | /learn --dismiss | /learn --history NAME [VERSION] | /learn --rollback NAME VERSION | /learn --disable NAME | /learn --stats [NAME] | /learn --timeline [NAME] | /learn --feedback NAME helpful|stale|misleading|irrelevant [evidence]"

// The UI owns the controller. A worker only receives a frozen request and skill
// list. It cannot write files, issue tools or modify the conversation.
type learningController struct {
	feedback       *learn.Feedback
	recent         map[string]skill.Use
	focus          string
	target         string
	feedbackReason string
	cfg            harness.LearningConfig
	sess           *agent.Session
	catalog        *skill.Catalog
	signals        learn.Signals
	ready          *learn.Proposal
	cancel         context.CancelFunc
	generation     uint64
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
	l.recent = nil
	l.focus, l.target = "", ""
	l.feedbackReason = ""
}

func (l *learningController) job(ctx context.Context, snap agent.LearningSnapshot, mode learn.Mode, guidance string, automatic bool, target string) func() learnResult {
	var existing []skill.Skill
	if l.catalog != nil {
		existing = l.catalog.List()
	}
	focus := l.focus
	req := snap.Request
	if cap := l.cfg.MaxOutputTokens; cap != nil && (req.MaxTokens <= 0 || *cap < req.MaxTokens) {
		req.MaxTokens = *cap
	}
	return func() learnResult {
		prop, usage, err := learn.DistillWithOptions(ctx, snap.Provider, req, existing, guidance, mode, learn.ReviewOptions{Target: target, Focus: focus, Automatic: automatic, Synthetic: snap.Synthetic})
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

// History and restore use local storage only. They never dispatch model calls.
func (l *learningController) command(ctx context.Context, args, root, cases string) (func() learnResult, string, error) {
	fields := strings.Fields(args)
	if len(fields) > 0 {
		switch fields[0] {
		case "--stats", "--timeline", "--feedback":
			if l.feedback == nil {
				return nil, "", fmt.Errorf("skill feedback disabled; enable -skill-feedback")
			}
			if fields[0] != "--feedback" {
				if len(fields) > 2 {
					return nil, "", fmt.Errorf("usage: /learn --stats [NAME]")
				}
				name := ""
				if len(fields) == 2 {
					name = fields[1]
				}
				if fields[0] == "--timeline" {
					line, err := l.feedback.Timeline(name)
					return nil, line, err
				}
				line, err := l.feedback.Report(name)
				return nil, line, err
			}
			return l.rate(ctx, fields)
		case "--history", "--rollback", "--disable":
			if len(fields) < 2 || len(fields) > 3 || fields[0] == "--rollback" && len(fields) != 3 || fields[0] == "--disable" && len(fields) != 2 {
				return nil, "", fmt.Errorf("usage: %s", learnHelp)
			}
			version := 0
			if len(fields) == 3 {
				n, err := strconv.Atoi(strings.TrimPrefix(fields[2], "v"))
				if err != nil || n < 1 {
					return nil, "", fmt.Errorf("expected a positive version number")
				}
				version = n
			}
			if fields[0] == "--history" {
				text, err := learn.History(root, cases, fields[1], version)
				return nil, text, err
			}
			if l.cancel != nil || l.ready != nil {
				return nil, "", fmt.Errorf("use /learn --review or /learn --dismiss before changing versions")
			}
			return func() learnResult {
				p, err := learn.PlanRestore(root, cases, fields[1], version)
				return learnResult{prop: p, err: err}
			}, "", nil
		}
	}
	job, err := l.manual(ctx, args)
	return job, "Learning dismissed.", err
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
		last := l.recent
		l.clear()
		l.recent = last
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
	return l.job(ctx, l.sess.LearningSnapshot(), mode, args, false, ""), nil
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
	if turn != nil && l.feedbackReason != "" {
		reason = l.feedbackReason
	}
	if reason == "" {
		return nil
	}
	l.signals = learn.Signals{}
	ctx, cancel := context.WithCancel(ctx)
	l.cancel = cancel
	l.generation++
	gen := l.generation
	l.feedbackReason = ""
	run := l.job(ctx, snap, l.mode(), "Automatic review. Consider only new evidence since prior learning. Skip unless a future task would benefit. A tool succeeding is not evidence that the user's task succeeded. Do not infer a root cause from an unverified claim.", true, l.target)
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
	if r.prop.Blocked != "" {
		return line + " · conflict · " + r.prop.SkillName + " · /learn --review for details or /learn --dismiss (not saved)"
	}
	return line + "\n" + r.prop.Action + " " + r.prop.SkillName + " · /learn --review or /learn --dismiss (not saved)"
}

func refreshSkills(sess *agent.Session, catalog *skill.Catalog, base string, skills []skill.Skill, prop *learn.Proposal) {
	if catalog != nil {
		catalog.Replace(skills)
	}
	if base != "" {
		delta := prop.Description
		if prop.Action == "disable" {
			delta = "personal skill disabled. Ignore earlier copies."
		}
		for _, s := range skills {
			if s.Name == prop.SkillName {
				delta = s.Description + " (re-read current version before use; ignore older copies)"
				break
			}
		}
		sess.RefreshSkills(base+skill.FormatPromptSection(skills), prop.SkillName, delta)
	}
}
