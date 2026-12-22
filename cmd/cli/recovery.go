package main

import (
	"context"
	"fmt"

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
		return ""
	}
	return "\n" + l.status(r)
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
		return "No learning checkpoint for this session."
	}
	state := r.State
	switch state {
	case "running":
		state = "interrupted"
	case "pending", "conflict":
		state += " · " + r.Candidate.SkillName + " · /learn --review or /learn --dismiss"
	}
	if r.Candidate == nil && r.State != "skipped" {
		state += " · /learn --retry or /learn --dismiss"
	}
	return "RSI · " + state + " · " + learnUsage(learnResult{mode: r.Mode, usage: r.Usage, retryLimit: r.RetryLimit})
}

func (l *learningController) retry(ctx context.Context, r *learn.Review) (func() learnResult, string, error) {
	if l.cancel != nil || l.ready != nil || r == nil || r.Candidate != nil || r.State == "skipped" {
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
	return l.reviewJob(ctx, snap, existing, *r), "", nil
}
