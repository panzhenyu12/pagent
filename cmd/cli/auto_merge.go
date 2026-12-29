package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/learn"
)

// Called by the automatic worker under reviewMu after its checkpoint is durable.
// Only newly reviewed edits may be committed. A user's deferred draft, or an
// alternative held for the same target, must not be swept into an automatic save.
func (l *learningController) mergeReviewed(ctx context.Context, file *learn.ReviewFile, prior, queue *learn.Review, digest string) (*learn.Review, string) {
	if file == nil || l.cfg.AutoMerge == nil || !*l.cfg.AutoMerge || l.cfg.ReviewChanges == nil || !*l.cfg.ReviewChanges {
		return queue, ""
	}
	items := queue.Items()
	held := prior.Items()
	for _, item := range items {
		if item.State == "conflict" {
			held = append(held, item)
		}
	}
	var lines []string
	var saved []*learn.Proposal
	var keep []learn.Review
	for _, item := range items {
		p := item.Candidate
		if item.State != "pending" || !item.Automatic || item.Digest != digest || !p.PrivateMerge(l.reviewRoot) || ctx.Err() != nil ||
			slices.ContainsFunc(held, func(v learn.Review) bool { return v.Candidate != nil && v.Candidate.SkillName == p.SkillName }) {
			keep = append(keep, item)
			continue
		}
		applied, err := item.ApplyAutomatic(l.reviewRoot, l.casesRoot)
		if err != nil {
			lines = append(lines, fmt.Sprintf("Auto-merge deferred · %s · %v", p.SkillName, err))
			keep = append(keep, item)
			continue
		}
		if err := l.feedback.RecordCorrection(l.sess.ID(), p, applied, true); err != nil {
			lines = append(lines, "Correction tracking: "+err.Error())
		}
		// Human curation labels are reserved for explicit approvals.
		saved = append(saved, p)
		lines = append(lines, fmt.Sprintf("✓ Auto-merged %s v%d · %s · /learn --rollback %s %d", p.SkillName, applied.Version, p.CheckSummary(), p.SkillName, applied.Version-1))
		if _, err := file.AfterMerge(nil, l.catalog.List(), applied); err != nil {
			lines = append(lines, "Skill suggestions: "+err.Error())
		}
	}
	if len(saved) > 0 {
		queue = learn.Queue(keep)
		if err := l.saveWithWaiting(file, queue); err != nil {
			lines = append(lines, "Checkpoint cleanup: "+err.Error())
		}
		refreshed, err := discoverAllSkills(l.workspace, l.skillsFlag, l.reviewRoot)
		if err != nil {
			lines = append(lines, "Skill index refresh failed: "+err.Error())
		} else {
			for _, p := range saved {
				refreshSkills(l.sess, l.catalog, l.basePrompt, refreshed, p)
			}
		}
	}
	notice := strings.Join(lines, "\n")
	if len(saved) > 0 {
		l.committed = notice
	}
	return queue, notice
}
