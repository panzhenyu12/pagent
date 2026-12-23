package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const learnHelp = "/learn [--context|--independent] [notes] | /learn --review | /learn --status | /learn --retry | /learn --dismiss | /learn --history NAME [VERSION] | /learn --rollback NAME VERSION | /learn --disable NAME | /learn --stats [NAME] | /learn --timeline [NAME] | /learn --feedback NAME helpful|stale|misleading|irrelevant [evidence]"

// The UI owns the controller. A worker only receives a frozen request and skill
// list. It can checkpoint the review, but cannot apply skills or issue tools.
type learningController struct {
	reviewRoot, workspace, sessionsDir string
	reviewMu                           sync.Mutex
	epoch                              uint64
	feedback                           *learn.Feedback
	recent                             map[string]skill.Use
	focus                              string
	target                             string
	feedbackReason                     string
	cfg                                harness.LearningConfig
	sess                               *agent.Session
	catalog                            *skill.Catalog
	signals                            learn.Signals
	ready                              *learn.Proposal
	offer                              bool // one automatic prompt per usable draft
	cancel                             context.CancelFunc
	generation                         uint64
}

type learnResult struct {
	prop       *learn.Proposal
	usage      provider.NormalizedUsage
	mode       learn.Mode
	err        error
	retryLimit int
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
	l.invalidateReview()
	l.generation++
	l.signals = learn.Signals{}
	l.ready = nil
	l.offer = false
	l.recent = nil
	l.focus, l.target = "", ""
	l.feedbackReason = ""
}

func (l *learningController) job(ctx context.Context, snap agent.LearningSnapshot, mode learn.Mode, guidance string, automatic bool, target string) func() learnResult {
	var existing []skill.Skill
	if l.catalog != nil {
		existing = l.catalog.List()
	}
	ref, _ := l.sess.LastRecordedTurn()
	return l.reviewJob(ctx, snap, existing, learn.Review{Turn: ref, Mode: mode, Automatic: automatic, Target: target, Focus: l.focus, Guidance: guidance})
}

func (l *learningController) reviewJob(ctx context.Context, snap agent.LearningSnapshot, existing []skill.Skill, record learn.Review) func() learnResult {
	req := snap.Request
	retry := 0
	if cap := l.cfg.RetryMaxOutputTokens; cap != nil {
		retry = *cap
	}
	if req.MaxTokens > 0 {
		retry = min(retry, req.MaxTokens)
	}
	if cap := l.cfg.MaxOutputTokens; cap != nil && (req.MaxTokens <= 0 || *cap < req.MaxTokens) {
		req.MaxTokens = *cap
	}
	file, err := l.reviewFile()
	recheck := record.Candidate
	record.State, record.Count, record.Digest = "running", len(req.Messages), snap.Digest()
	record.Candidate = nil
	record.RetryLimit = 0
	l.reviewMu.Lock()
	l.epoch++
	epoch := l.epoch
	if err == nil && recheck == nil {
		err = file.Save(&record)
	}
	l.reviewMu.Unlock()
	return func() learnResult {
		if err != nil {
			return learnResult{err: fmt.Errorf("learning checkpoint: %w", err)}
		}
		options := learn.ReviewOptions{Target: record.Target, Focus: record.Focus, Automatic: record.Automatic, Synthetic: snap.Synthetic, RetryMaxTokens: retry, OnRetry: func(limit int) { record.RetryLimit = limit }}
		options.Recheck = recheck
		var partial *learn.Proposal
		options.OnPartial = func(p *learn.Proposal, usage provider.NormalizedUsage) error {
			l.reviewMu.Lock()
			defer l.reviewMu.Unlock()
			if epoch != l.epoch {
				return context.Canceled
			}
			marker := record
			marker.State, marker.Candidate, marker.Guidance, marker.Focus = "pending", p, "", ""
			marker.Usage = marker.Usage.Add(usage)
			partial = p
			return file.Save(&marker)
		}
		prop, usage, runErr := learn.DistillWithOptions(ctx, snap.Provider, req, existing, record.Guidance, record.Mode, options)
		snap.RecordUsage(usage)
		if runErr == nil {
			runErr = ctx.Err()
		}
		record.Usage = record.Usage.Add(usage)
		switch {
		case runErr != nil && partial != nil:
			record.State, record.Candidate = "pending", partial
		case runErr != nil && recheck != nil:
			record.State, record.Candidate = "conflict", recheck
		case errors.Is(runErr, learn.ErrTruncated):
			record.State = "truncated"
		case errors.Is(runErr, context.Canceled):
			record.State = "canceled"
		case runErr != nil:
			record.State = "failed"
		case prop.Action == "skip":
			record.State = "skipped"
		default:
			record.State, record.Candidate = "pending", prop
			if prop.Blocked != "" {
				record.State = "conflict"
			}
		}
		if record.State == "pending" || record.State == "skipped" {
			record.Guidance, record.Focus = "", ""
		}
		l.reviewMu.Lock()
		if l.epoch == epoch {
			if e := file.Save(&record); e != nil {
				runErr = errors.Join(runErr, fmt.Errorf("learning checkpoint: %w", e))
			}
		}
		l.reviewMu.Unlock()
		if runErr != nil && record.Candidate != nil && file != nil {
			runErr = fmt.Errorf("%w · /learn --status or /learn --review", runErr)
		} else if runErr != nil && file != nil {
			runErr = fmt.Errorf("%w · /learn --status or /learn --retry", runErr)
		}
		return learnResult{prop: prop, usage: usage, mode: record.Mode, err: runErr, retryLimit: record.RetryLimit}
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
	if strings.TrimSpace(args) == "--dismiss" {
		if err := l.forgetReview(); err != nil {
			return nil, "", err
		}
	} else {
		state, err := l.storedReview()
		if err != nil {
			return nil, "", err
		}
		if l.cancel == nil && l.ready == nil && state != nil && state.Candidate != nil {
			l.ready = state.Candidate
		}
		switch strings.TrimSpace(args) {
		case "--status":
			return nil, l.status(state), nil
		case "--retry":
			return l.retry(ctx, state)
		}
		if state != nil && state.State != "skipped" && state.Candidate == nil && l.cancel == nil {
			command := ""
			if len(fields) > 0 {
				command = fields[0]
			}
			switch command {
			case "--stats", "--timeline", "--history", "--feedback":
				// Local inspection and votes leave the failed checkpoint intact.
			default:
				return nil, "", errors.New(l.status(state))
			}
		}
	}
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
	if job == nil && err == nil {
		return nil, "Learning dismissed.", nil
	}
	return job, "", err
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
			return nil, fmt.Errorf("no pending learning proposal%s", l.otherReviews())
		}
		proposal := l.ready
		l.offer = false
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
	if state, err := l.storedReview(); err != nil || state != nil && state.State != "skipped" {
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
	line := fmt.Sprintf("/learn %s · input %d · cached %d (%s) · miss %d · write %d · output %d", r.mode, u.TotalInput(), u.CacheRead, cacheHit(u), u.UncachedInput, u.CacheWrite, u.Output)
	if r.retryLimit > 0 {
		line += fmt.Sprintf(" · truncation retry (limit %d)", r.retryLimit)
	}
	return line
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
	if summary := r.prop.CheckSummary(); summary != "" {
		line += " · " + summary
	}
	hint := " (not saved)"
	if l.reviewRoot != "" {
		hint = " (local draft, not applied)"
	}
	if r.prop.Blocked != "" {
		return line + " · conflict · " + r.prop.SkillName + " · /learn --review for details or /learn --dismiss" + hint
	}
	l.offer = true
	return line + "\n" + r.prop.Action + " " + r.prop.SkillName + hint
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
