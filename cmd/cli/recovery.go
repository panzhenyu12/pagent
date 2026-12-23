package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func (l *learningController) reviewFile() (*learn.ReviewFile, error) {
	if l.reviewRoot == "" {
		return nil, nil
	}
	return learn.NewReviewFile(l.reviewRoot, l.workspace, l.sess.ID())
}

func (l *learningController) invalidateReview() {
	l.reviewMu.Lock()
	l.epoch++
	l.reviewMu.Unlock()
}

// Reset and explicit dismissal invalidate any in-flight worker before unlink.
// Normal exit or session switching leaves the checkpoint available on resume.
func (l *learningController) forgetReview() error {
	if l == nil {
		return nil
	}
	l.invalidateReview()
	file, err := l.reviewFile()
	if err != nil {
		return err
	}
	if err = file.Save(nil); err == nil {
		l.ready = nil
		l.offer = false
	}
	return err
}

func (l *learningController) storedReview() (*learn.Review, error) {
	file, err := l.reviewFile()
	if err != nil {
		return nil, err
	}
	return file.Load()
}

func (l *learningController) notice() string {
	if l == nil || l.reviewRoot == "" {
		return ""
	}
	r, err := l.storedReview()
	if err != nil {
		return "\nRSI · " + err.Error()
	}
	if r == nil || r.State == "skipped" {
		return l.otherReviews()
	}
	// Only restore a usable draft from the active session on an interactive
	// launch or explicit switch. Pipes and one-shot runs have Auto disabled.
	if r.Automatic && r.State == "pending" && l.cfg.Auto != nil && *l.cfg.Auto {
		l.ready, l.offer = r.Candidate, true
		return "\nRSI · restored local draft · " + r.Candidate.SkillName
	}
	return "\n" + l.status(r)
}

// Only point to this workspace's daily sessions. Never silently change the
// active context or attach a different conversation's candidate to this one.
func (l *learningController) otherReviews() string {
	if l.sessionsDir == "" || l.reviewRoot == "" {
		return ""
	}
	logs, err := agent.ListSessions(l.sessionsDir)
	if err != nil {
		return ""
	}
	var b strings.Builder
	shown := 0
	for _, log := range logs {
		if log.ID == l.sess.ID() {
			continue
		}
		file, err := learn.NewReviewFile(l.reviewRoot, l.workspace, log.ID)
		if err != nil {
			continue
		}
		r, err := file.Load()
		if err != nil || r == nil || r.Candidate == nil {
			continue
		}
		fmt.Fprintf(&b, "\nRSI · %s in this workspace · /sessions %s", r.State, log.ID)
		shown++
		if shown == 3 {
			break
		}
	}
	return b.String()
}

func (l *learningController) previewClosed(p *learn.Proposal) string {
	if l.reviewRoot != "" && (p.Action == "create" || p.Action == "merge") {
		return "Skill unchanged. Draft kept locally · /learn --review or /learn --dismiss"
	}
	return "Cancelled /learn (nothing saved)."
}

func (l *learningController) status(r *learn.Review) string {
	if l.cancel != nil {
		return "Learning in progress."
	}
	if r == nil {
		if l.ready != nil {
			return "Pending · /learn --review or /learn --dismiss"
		}
		return "No learning checkpoint for this session." + l.otherReviews()
	}
	state := r.State
	switch state {
	case "running":
		state = "interrupted"
	case "pending", "conflict":
		state += " · " + r.Candidate.SkillName
		if summary := r.Candidate.CheckSummary(); summary != "" {
			state += " · " + summary
		}
		if r.State == "conflict" && r.Candidate.CanRetry() {
			state += " · /learn --retry"
		}
		state += " · /learn --review or /learn --dismiss"
	}
	if r.Candidate == nil && r.State != "skipped" {
		state += " · /learn --retry or /learn --dismiss"
	}
	return "RSI · " + state + " · " + learnUsage(learnResult{mode: r.Mode, usage: r.Usage, retryLimit: r.RetryLimit})
}

func (l *learningController) retry(ctx context.Context, r *learn.Review) (func() learnResult, string, error) {
	conflict := r != nil && r.State == "conflict" && r.Candidate.CanRetry()
	if l.cancel != nil || r == nil || !conflict && (l.ready != nil || r.Candidate != nil) || r.State == "skipped" {
		return nil, "", fmt.Errorf("no failed learning to retry · /learn --status")
	}
	snap, err := l.sess.RetrySnapshot(r.Count, r.Digest)
	if err != nil {
		return nil, "", err
	}
	var existing []skill.Skill
	if l.catalog != nil {
		existing = l.catalog.List()
	}
	if conflict {
		r.Target = r.Candidate.SkillName
		l.ready = nil
		l.offer = false
	}
	return l.reviewJob(ctx, snap, existing, *r), "", nil
}
