package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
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

// Only a session reset drops the entire queue. Approval and dismissal
// consume the displayed item, leaving unrelated work and failures intact.
func (l *learningController) forgetReview() error {
	if l == nil {
		return nil
	}
	return l.replaceQueue(nil)
}

func pendingDrafts(q *learn.Review) int {
	n := 0
	for _, r := range q.Items() {
		if r.State == "pending" {
			n++
		}
	}
	return n
}

func (l *learningController) replaceQueue(q *learn.Review) error {
	l.invalidateReview()
	f, err := l.reviewFile()
	if err != nil {
		return err
	}
	if err = f.Save(q); err != nil {
		return err
	}
	if f == nil {
		l.memory = q
	}
	l.ready, l.offer = nil, false
	l.pending = pendingDrafts(q)
	if q != nil {
		l.ready = q.Candidate
		l.offer = q.State == "pending"
	}
	return nil
}

func (l *learningController) afterApproval(p *learn.Proposal, applied *learn.ApplyResult) error {
	// Maintenance previews do not occupy a learning slot.
	if p.Action != "create" && p.Action != "merge" {
		return nil
	}
	err := l.advanceReview()
	if p.Action != "merge" || l.catalog == nil {
		return err
	}
	l.reviewMu.Lock()
	defer l.reviewMu.Unlock()
	file, e := l.reviewFile()
	if e != nil {
		return errors.Join(err, e)
	}
	items, e := file.AfterMerge(l.advice, l.catalog.List(), applied)
	if e == nil && file == nil {
		l.advice = items
	}
	return errors.Join(err, e)
}

func (l *learningController) remainingIssue() string {
	if l.ready == nil {
		if r, err := l.storedReview(); err == nil && r != nil && r.State != "skipped" && r.Candidate == nil {
			return "\n" + l.status(r)
		}
	}
	return ""
}

func (l *learningController) advanceReview() error {
	q, err := l.storedReview()
	if err != nil {
		return err
	}
	if q == nil {
		return l.replaceQueue(nil)
	}
	return l.replaceQueue(learn.Queue(q.More))
}

func (l *learningController) cancelWork() error {
	l.cancel()
	l.reviewMu.Lock()
	l.epoch++
	saved := l.committed
	l.reviewMu.Unlock()
	if saved != "" {
		// The result in flight owns the remaining queue. Do not roll it back.
		return fmt.Errorf("review already applied · %s", saved)
	}
	l.cancel = nil
	l.generation++
	l.waiting = nil
	l.lastAuto = ""
	prior := l.before
	l.before = nil
	return l.replaceQueue(prior)
}

func (l *learningController) storedReview() (*learn.Review, error) {
	file, err := l.reviewFile()
	if err != nil {
		return nil, err
	}
	if file == nil {
		return l.memory, nil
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
		l.pending = pendingDrafts(r)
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
		if err != nil || r == nil || r.Candidate == nil && r.State != "failed" {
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

// A saved sibling and a failed review can share the same snapshot.
func (l *learningController) savedInTurn(ref agent.TurnRef) string {
	if ref.Seq == 0 || l.reviewRoot == "" {
		return ""
	}
	hash, err := curation.WorkspaceHash(l.workspace)
	if err != nil {
		return ""
	}
	labels, _ := curation.Load(cmp.Or(l.curationRoot, l.reviewRoot), hash, l.sess.ID())
	var saved []string
	for _, label := range labels {
		if label.Kind == curation.Positive && label.TurnStart == ref.Seq && label.MsgCount == ref.Count && label.Digest == ref.Digest {
			saved = append(saved, label.SkillName)
		}
	}
	if len(saved) == 0 {
		return ""
	}
	return " · already saved from this turn: " + strings.Join(saved, ", ")
}

func (l *learningController) issueDetail(r learn.Review) string {
	var detail string
	if r.Turn.Seq != 0 {
		detail = fmt.Sprintf(" · turn %d", r.Turn.Seq)
	}
	if r.Failure != "" {
		detail += " · " + r.Failure
	} else if r.State == "failed" {
		detail += " · failure stage not recorded"
	}
	return detail + l.savedInTurn(r.Turn)
}

func (l *learningController) status(r *learn.Review) string {
	if l.cancel != nil {
		return fmt.Sprintf("Learning in progress · %d waiting turns · %d earlier reviews", len(l.waiting), len(l.before.Items()))
	}
	if r == nil {
		if l.ready != nil {
			return "Pending · /learn --review or /learn --dismiss"
		}
		return "No learning checkpoint for this session." + l.otherReviews()
	}
	state := r.State
	switch state {
	case "running", "queued":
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
		state += l.issueDetail(*r) + " · /learn --retry or /learn --dismiss"
	}
	for i, v := range r.More {
		state += fmt.Sprintf("\n  #%d · %s", i+2, v.State)
		if v.Candidate != nil {
			state += " · " + v.Candidate.SkillName
		} else {
			state += l.issueDetail(v)
		}
	}
	if r.Candidate == nil && r.Usage.TotalTokens() == 0 {
		return "RSI · " + state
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
	rest := learn.Queue(r.More)
	r.More = nil
	run := l.reviewJob(ctx, snap, existing, *r, rest, false)
	return func() learnResult {
		result := run()
		// Never send a raw retry for approval if the queue held or
		// filtered some of its edits against an unresolved conflict.
		if result.err == nil && result.prop != nil && result.prop.Action != "skip" && result.prop.Blocked == "" {
			if result.queue == nil || result.queue.State != "pending" {
				result.err = fmt.Errorf("changes held for review · /learn --status")
			} else {
				result.prop = result.queue.Candidate
			}
		}
		return result
	}, "", nil
}
