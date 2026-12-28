package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type interruptedReview struct{ *taskModel }

func (p interruptedReview) Complete(ctx context.Context, r provider.TurnRequest) (provider.TurnResponse, error) {
	if len(p.replies) == 0 {
		return provider.TurnResponse{}, errors.New("interrupted")
	}
	return p.taskModel.Complete(ctx, r)
}

func TestAutomaticFailureAndExplicitRetry(t *testing.T) {
	for _, limit := range []int{1, 2, 3} {
		c, _, turn := continuousFixture(t)
		on := true
		c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on
		answers := []string{goalReview, `{"proposals":[` + createDraft + `]}`, decisionKeep, `{"missing":[]}`}
		p := interruptedReview{&taskModel{stubProvider{"mock", "runtime"}, answers[:limit]}}
		if err := c.sess.SwitchProvider(p); err != nil {
			t.Fatal(err)
		}
		r := c.automatic(t.Context(), &turn)()
		line := c.receive(r)
		if len(p.replies) != 0 || r.usage.Output != limit*42 {
			t.Fatal("lost accounting", line)
		}
		q, err := c.storedReview()
		if err != nil || q == nil {
			t.Fatal(err)
		}
		if limit == 3 {
			if q.Candidate == nil || q.State != "pending" || r.err != nil {
				t.Fatal("lost validated proposal", q, r.err)
			}
			continue
		}
		if q.State != "failed" || r.err == nil {
			t.Fatal(q, r.err)
		}
		if limit == 2 {
			// An earlier process exited with this item still waiting.
			q.State = "queued"
			if err := c.replaceQueue(q); err != nil {
				t.Fatal(err)
			}
			c.clear()
		}
		p.replies = answers
		retry, _, err := c.command(t.Context(), "--retry", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if result := retry(); result.err != nil || result.prop == nil || len(p.replies) != 0 {
			t.Fatal("retry failed", result.err)
		}
	}
}

func TestFrozenCheckpointNotCreditedToCompletedTurn(t *testing.T) {
	c, p, _ := stepFixture(t, agent.LoopGuardConfig{MaxSteps: 1})
	snap := c.sess.LearningSnapshot()
	// Freeze just after the tool result. Only the live session has the summary.
	snap.Request.Messages = snap.Request.Messages[:snap.LastTurn+3]
	empty := snap
	empty.Request.Messages = empty.Request.Messages[:snap.LastTurn+1]
	if c.schedule(t.Context(), empty, nil, "provider interruption") != nil {
		t.Fatal("review without evidence")
	}
	job := c.schedule(t.Context(), snap, nil, "before compaction")
	if job == nil {
		t.Fatal("missing review")
	}
	r := job()
	c.receive(r)
	q, err := c.storedReview()
	if err != nil || r.err != nil || q == nil || q.Candidate == nil || q.Turn.Seq != 0 || !q.Turn.Interrupted || q.Digest != snap.Digest() {
		t.Fatal(err, r.err, q)
	}
	if len(p.requests[len(p.requests)-1].Messages) != len(snap.Request.Messages)+1 {
		t.Fatal("used new context")
	}
	applied, err := learn.Apply(c.reviewRoot, "", q.Candidate)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.tagApplied(q.Candidate, applied); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(c.reviewRoot, ".curation")); !os.IsNotExist(err) {
		t.Fatal("labeled interrupted task")
	}
	if c.schedule(t.Context(), snap, nil, "provider interruption") != nil {
		t.Fatal("repeated checkpoint")
	}
}

func TestRelatedSuggestionRequiresFreshReviewAfterMerge(t *testing.T) {
	c, _, turn := continuousFixture(t)
	on := true
	c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on
	ss := c.catalog.List()
	ss[0].Scope = "workspace"
	c.catalog.Replace(ss)
	const tip = `{"issue":"duplicate","action":"revise","target":"job-trace","before":"Two sections overlap","after":"Clarify the scope","evidence":[{"name":"job-trace","quote":"Inspect job events"}]}`
	p := &taskModel{stubProvider{"mock", "runtime"}, []string{goalReview, `{"proposals":[` + mergeDraft + `],"suggestions":[` + tip + `]}`, decisionKeep, `{"missing":[]}`, `{"action":"skip","summary":"already fixed"}`}}
	if err := c.sess.SwitchProvider(p); err != nil {
		t.Fatal(err)
	}
	c.receive(c.automatic(t.Context(), &turn)())
	_, before, err := c.findSuggestion("", false)
	if err != nil || before == "" || c.ready == nil {
		t.Fatal(err, before)
	}
	old := strings.Fields(before)[0]
	if _, _, err = c.command(t.Context(), "--manage "+old, c.reviewRoot, ""); err == nil {
		t.Fatal("raced pending edit")
	}
	res, err := learn.Apply(c.reviewRoot, "", c.ready)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.afterApproval(c.ready, res); err != nil {
		t.Fatal(err)
	}
	c.clear()
	_, list, err := c.findSuggestion("", false)
	if err != nil || !strings.Contains(list, "recheck required") {
		t.Fatal("lost suggestion", err, list)
	}
	id := strings.Fields(list)[0]
	if id == old {
		t.Fatal("reused stale reference")
	}
	if _, _, err = c.command(t.Context(), "--manage "+old, c.reviewRoot, ""); err == nil {
		t.Fatal("stale id accepted")
	}
	run, _, err := c.command(t.Context(), "--manage "+id, c.reviewRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	if r := run(); r.err != nil || r.prop.Action != "skip" || len(p.replies) != 0 {
		t.Fatal("missing independent review", r.err)
	}
}

func TestLearnHelpIsLocal(t *testing.T) {
	var l learningController
	job, help, err := l.command(t.Context(), "--help", "", "")
	if job != nil || err != nil || !strings.Contains(help, "--manage") || strings.Contains(learnHelp, "--organize") {
		t.Fatal(help, err)
	}
}
