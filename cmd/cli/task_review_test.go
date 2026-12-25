package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type taskModel struct {
	stubProvider
	replies []string
}

func (p *taskModel) Complete(ctx context.Context, r provider.TurnRequest) (provider.TurnResponse, error) {
	reply := p.replies[0]
	p.replies = p.replies[1:]
	return provider.TurnResponse{Text: reply, Usage: provider.NormalizedUsage{UncachedInput: 123, Output: 42}}, nil
}

const goalReview = `{"goal":"find delays","criteria":"account for missing delivery","outcome":"observed","lessons":["check records","look at queue"]}`
const createDraft = `{"action":"create","skill_name":"delivery","description":"Inspect records","changes":[{"kind":"add","scope":"delivery","text":"- Check identifiers.","reason":"observed","quote":"tool evidence"}]}`
const mergeDraft = `{"action":"merge","skill_name":"job-trace","changes":[{"kind":"add","scope":"queue","text":"- Check queue.","reason":"observed","quote":"tool evidence"}]}`
const decisionKeep = `{"repairs":[{"id":1,"decision":"keep"}]}`

func TestTaskProposalsConfirmedSeparately(t *testing.T) {
	for _, auto := range []bool{true, false} {
		c, _, turn := continuousFixture(t)
		on := true
		c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on
		p := &taskModel{stubProvider{"mock", "runtime"}, []string{goalReview, `{"proposals":[` + createDraft + "," + mergeDraft + "]}", decisionKeep, decisionKeep, `{"missing":[]}`}}
		if err := c.sess.SwitchProvider(p); err != nil {
			t.Fatal(err)
		}
		before := c.sess.TotalUsage()
		if auto {
			result := c.automatic(t.Context(), &turn)()
			if result.err != nil {
				t.Fatal(result.err)
			}
			if !strings.Contains(c.receive(result), "2 review items") {
				t.Fatal("missing queue notice")
			}
		} else {
			job, err := c.manual(t.Context(), "check this task")
			if err != nil {
				t.Fatal(err)
			}
			if result := job(); result.err != nil || result.prop.SkillName != "delivery" {
				t.Fatal(result.err)
			}
		}
		if c.sess.TotalUsage().Output-before.Output != 5*42 {
			t.Fatal("billed review more than once")
		}
		c.clear()
		q, err := c.storedReview()
		if err != nil || q.State != "pending" || len(q.More) != 1 || q.Candidate.SkillName != "delivery" || q.More[0].Candidate.SkillName != "job-trace" || q.More[0].Turn != q.Turn || q.Turn.Seq == 0 || q.More[0].Usage.Output != 0 {
			t.Fatal(err, q)
		}
		if _, err := os.Stat(filepath.Join(c.reviewRoot, "delivery", "SKILL.md")); !os.IsNotExist(err) {
			t.Fatal("applied before approval")
		}
		if err = c.advanceReview(); err != nil || c.ready == nil || c.ready.SkillName != "job-trace" || !c.offer {
			t.Fatal("lost second proposal", err)
		}
		if _, err = learn.Apply(c.reviewRoot, "", c.ready); err != nil {
			t.Fatal(err)
		}
		if err = c.advanceReview(); err != nil || c.ready != nil || len(p.replies) != 0 {
			t.Fatal(err)
		}
	}
}

func TestFailedSiblingKeepsVerifiedDraft(t *testing.T) {
	c, _, turn := continuousFixture(t)
	on := true
	c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on
	p := &taskModel{stubProvider{"mock", "runtime"}, []string{goalReview, `{"proposals":[` + mergeDraft + "," + createDraft + "]}", "malformed", decisionKeep}}
	if err := c.sess.SwitchProvider(p); err != nil {
		t.Fatal(err)
	}
	result := c.automatic(t.Context(), &turn)()
	line := c.receive(result)
	q, err := c.storedReview()
	if err != nil || q == nil || q.State != "pending" || q.Candidate.SkillName != "delivery" || len(q.More) != 1 || q.More[0].State != "failed" || !strings.Contains(line, "partial review") || !strings.Contains(line, "evidence review") {
		t.Fatal("lost partial work", err, line)
	}
}

func TestPartialReviewStatusAndRecovery(t *testing.T) {
	c, _, turn := continuousFixture(t)
	on := true
	c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on
	p := &taskModel{stubProvider{"mock", "runtime"}, []string{goalReview, `{"proposals":[` + createDraft + `]}`, decisionKeep, "private invalid response", "private invalid response", goalReview, `{"proposals":[]}`, `{"missing":[]}`}}
	if err := c.sess.SwitchProvider(p); err != nil {
		t.Fatal(err)
	}
	line := c.receive(c.automatic(t.Context(), &turn)())
	q, err := c.storedReview()
	if err != nil || q == nil || q.Candidate == nil || len(q.More) != 1 || q.More[0].Failure != "partial review / coverage review / invalid response" || strings.Contains(line, "private invalid response") {
		t.Fatal(err, line)
	}
	res, err := learn.Apply(c.reviewRoot, "", q.Candidate)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.tagApplied(q.Candidate, res); err != nil {
		t.Fatal(err)
	}
	if err = c.afterApproval(q.Candidate, res); err != nil {
		t.Fatal(err)
	}
	c.clear()
	status := c.remainingIssue()
	if !strings.Contains(status, "coverage review") || !strings.Contains(status, "already saved from this turn: delivery") || !strings.Contains(status, "--retry") || strings.Contains(status, "input 0") {
		t.Fatal(status)
	}
	r, err := c.storedReview()
	if err != nil {
		t.Fatal(err)
	}
	r.Failure = ""
	if !strings.Contains(c.status(r), "failure stage not recorded") {
		t.Fatal("legacy failure presented as diagnosed")
	}
	r.Turn.Digest = "unrelated"
	if strings.Contains(c.status(r), "already saved") {
		t.Fatal("matched wrong evidence")
	}
	retry, _, err := c.command(t.Context(), "--retry", "", "")
	if err != nil {
		t.Fatal(err)
	}
	result := retry()
	if result.err != nil || result.queue == nil || result.queue.State != "skipped" || result.queue.Failure != "" || c.remainingIssue() != "" || len(p.replies) != 0 {
		t.Fatal(result.err, c.remainingIssue())
	}
	if _, err := os.Stat(res.SkillPath); err != nil {
		t.Fatal("retry lost saved skill", err)
	}
}
