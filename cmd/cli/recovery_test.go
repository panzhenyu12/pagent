package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type limitedProvider struct {
	*learningProvider
	left int
}

func (p *limitedProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if p.left == 0 {
		return p.learningProvider.Complete(ctx, req)
	}
	p.left--
	p.requests = append(p.requests, req)
	return provider.TurnResponse{StopReason: provider.StopMaxTokens, Text: "broken draft", Usage: provider.NormalizedUsage{CacheRead: 50, Output: req.MaxTokens}}, nil
}

func TestReviewRetryAndRestore(t *testing.T) {
	c, p, turn := newLearningFixture(t)
	c.reviewRoot, c.workspace = t.TempDir(), t.TempDir()
	limit := 10000
	c.cfg.RetryMaxOutputTokens = &limit
	if err := c.sess.SwitchProvider(&limitedProvider{p, 1}); err != nil {
		t.Fatal(err)
	}
	history := c.sess.History()
	run := c.automatic(t.Context(), &turn)
	if run == nil {
		t.Fatal("not triggered")
	}
	result := run()
	line := c.receive(result)
	if result.err != nil || !strings.Contains(line, "limit 7062") || len(p.requests) != 4 {
		t.Fatal(line, len(p.requests))
	}
	a, b := p.requests[2], p.requests[3]
	if a.MaxTokens != 5000 || b.MaxTokens != 7062 || b.ThinkingLevel != provider.ThinkingMedium || !reflect.DeepEqual(history, b.Messages[:len(history)]) || len(b.Messages) != len(history)+1 || strings.Contains(b.Messages[len(history)].Content, "broken draft") || !reflect.DeepEqual(history, c.sess.History()) {
		t.Fatal("prefix drift or runtime cap ignored")
	}
	if u := c.sess.TotalUsage(); u.Output != 5060 || u.CacheRead != 850 {
		t.Fatal(u)
	}
	c.clear()
	if c.automatic(t.Context(), &turn) != nil {
		t.Fatal("overwrote pending proposal")
	}
	_, info, err := c.command(t.Context(), "--status", "", "")
	if err != nil || !strings.Contains(info, "pending") || !strings.Contains(info, "5060") {
		t.Fatal(info, err)
	}
	job, _, err := c.command(t.Context(), "--review", "", "")
	if err != nil || job == nil || job().prop.SkillName != "job-trace" || len(p.requests) != 4 {
		t.Fatal(err)
	}
	if _, _, err := c.command(t.Context(), "--dismiss", "", ""); err != nil {
		t.Fatal(err)
	}
	if r, err := c.storedReview(); err != nil || r != nil {
		t.Fatal(r, err)
	}
}

func TestRetryOnlyOriginalTurn(t *testing.T) {
	c, p, turn := newLearningFixture(t)
	c.reviewRoot, c.workspace = t.TempDir(), t.TempDir()
	limit := 6000
	c.cfg.RetryMaxOutputTokens = &limit
	if err := c.sess.SwitchProvider(&limitedProvider{p, 2}); err != nil {
		t.Fatal(err)
	}
	result := c.automatic(t.Context(), &turn)()
	c.receive(result)
	if !errors.Is(result.err, learn.ErrTruncated) || len(p.requests) != 4 {
		t.Fatal(result.err)
	}
	c.clear()
	r, err := c.storedReview()
	if err != nil || r == nil || r.State != "truncated" || r.Candidate != nil {
		t.Fatal(r, err)
	}
	if _, _, err := c.command(t.Context(), "--review", "", ""); err == nil {
		t.Fatal("truncated draft reviewable")
	}
	next := &learningProvider{stubProvider: stubProvider{"mock", "updated"}}
	if err := c.sess.SwitchProvider(next); err != nil {
		t.Fatal(err)
	}
	c.sess.SetThinkingLevel(provider.ThinkingHigh)
	if _, err := c.sess.RunTurn(t.Context(), "unrelated follow-up"); err != nil {
		t.Fatal(err)
	}
	job, _, err := c.command(t.Context(), "--retry", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := job(); got.err != nil || got.prop == nil {
		t.Fatal(got.err)
	}
	req := next.requests[len(next.requests)-1]
	if req.ThinkingLevel != provider.ThinkingHigh || !reflect.DeepEqual(req.Messages, p.requests[2].Messages) {
		t.Fatal("retry included a later turn or stale runtime config")
	}
	if r, err = c.storedReview(); err != nil || r.State != "pending" || r.Usage.Output != 11060 || c.sess.TotalUsage().Output != 11060 {
		t.Fatal(r, err)
	}
}

func TestInterruptedReviewAndDismiss(t *testing.T) {
	c, p, turn := newLearningFixture(t)
	c.reviewRoot, c.workspace = t.TempDir(), t.TempDir()
	run := c.automatic(t.Context(), &turn)
	c.clear()
	c.receive(run())
	_, info, err := c.command(t.Context(), "--status", "", "")
	if err != nil || !strings.Contains(info, "interrupted") {
		t.Fatal(info, err)
	}
	c.sess.Reset()
	if _, _, err := c.command(t.Context(), "--retry", "", ""); err == nil || len(p.requests) != 2 {
		t.Fatal("missing context was retried")
	}
	if _, _, err := c.command(t.Context(), "--dismiss", "", ""); err != nil {
		t.Fatal(err)
	}
	job := c.job(t.Context(), c.sess.LearningSnapshot(), learn.Context, "new notes", false, "")
	if _, _, err := c.command(t.Context(), "--dismiss", "", ""); err != nil {
		t.Fatal(err)
	}
	job()
	if r, err := c.storedReview(); err != nil || r != nil {
		t.Fatal("late write after dismissal", r, err)
	}
}

func TestNewSessionFindsOnlyWorkspaceDrafts(t *testing.T) {
	c, provider, _ := newLearningFixture(t)
	c.reviewRoot, c.workspace, c.sessionsDir = t.TempDir(), t.TempDir(), t.TempDir()
	id := "sess_20260101_000000_1234abcd"
	other := "sess_20260101_000001_1234abcd"
	for _, x := range []struct{ workspace, id string }{{c.workspace, id}, {t.TempDir(), other}} {
		if err := os.WriteFile(filepath.Join(c.sessionsDir, x.id+".jsonl"), []byte("private"), 0600); err != nil {
			t.Fatal(err)
		}
		f, err := learn.NewReviewFile(c.reviewRoot, x.workspace, x.id)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Save(&learn.Review{State: "pending", Digest: "hash", Mode: learn.Context, Candidate: &learn.Proposal{Action: "create", SkillName: "private-skill", MarkdownBody: "hidden"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, status, err := c.command(t.Context(), "--status", "", "")
	if err != nil {
		t.Fatal(err)
	}
	job, _, err := c.command(t.Context(), "--review", "", "")
	if err == nil || job != nil || c.ready != nil || len(provider.requests) != 2 {
		t.Fatal("attached another session")
	}
	for _, line := range []string{c.notice(), status, err.Error()} {
		if !strings.Contains(line, "/sessions "+id) || strings.Contains(line, other) || strings.Contains(line, "private") || strings.Contains(line, "hidden") {
			t.Fatal(line)
		}
	}
}
