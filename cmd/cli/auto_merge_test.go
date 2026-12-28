package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/learn"
)

func TestAutomaticPrivateMergeAfterSupplement(t *testing.T) {
	for _, tc := range []struct {
		scope   string
		enabled bool
	}{{"workspace", true}, {"workspace", false}, {"shared", true}} {
		c, _, turn := continuousFixture(t)
		c.reviewRoot = filepath.Join(c.workspace, "library", ".workspaces", "test")
		target := c.reviewRoot
		if tc.scope == "shared" {
			target = learn.SharedDir(target)
		}
		base, err := learn.Apply(target, "", &learn.Proposal{Action: "create", SkillName: "job-trace", Description: "Inspect jobs", MarkdownBody: "- Check events."})
		if err != nil {
			t.Fatal(err)
		}
		entries, err := discoverAllSkills(c.workspace, "", c.reviewRoot)
		if err != nil {
			t.Fatal(err)
		}
		c.catalog.Replace(entries)
		on := true
		legacy := 1
		c.cfg.AutoMaxRequests = &legacy
		c.cfg.AutoMerge, c.cfg.TaskReview, c.cfg.ReviewChanges = &tc.enabled, &on, &on
		another := strings.Replace(mergeDraft, "Check queue.", "Check delivery.", 1)
		p := &taskModel{stubProvider{"mock", "runtime"}, []string{
			goalReview, `{"proposals":[` + createDraft + "," + mergeDraft + "]}", decisionKeep, decisionKeep, `{"missing":["delivery"]}`,
			`{"proposals":[` + another + "]}", decisionKeep,
		}}
		if err = c.sess.SwitchProvider(p); err != nil {
			t.Fatal(err)
		}
		result := c.automatic(t.Context(), &turn)()
		if tc.enabled && tc.scope == "workspace" {
			if err = c.cancelWork(); err == nil || !strings.Contains(err.Error(), "Auto-merged") {
				t.Fatal("cancel lost an already committed revision", err)
			}
		}
		line := c.receive(result)
		if result.err != nil || len(p.replies) != 0 || result.usage.Output != 7*42 || !strings.Contains(line, "requests 7") {
			t.Fatal(line, result.err)
		}
		q, err := c.storedReview()
		if err != nil || q == nil || q.State != "pending" || q.Candidate.SkillName != "delivery" || c.ready == nil || !c.ready.SameDraft(q.Candidate) {
			t.Fatal("new skill should still await confirmation", line, err)
		}
		body, err := os.ReadFile(base.SkillPath)
		if err != nil {
			t.Fatal(err)
		}
		if tc.enabled && tc.scope == "workspace" {
			if len(q.More) != 0 || c.pending != 1 || !strings.Contains(line, "Auto-merged job-trace v2") || !strings.Contains(line, "--rollback job-trace 1") || !strings.Contains(string(body), "Check queue.") || !strings.Contains(string(body), "Check delivery.") {
				t.Fatal(line, string(body))
			}
			job, _, err := c.command(t.Context(), "--rollback job-trace 1", c.reviewRoot, "")
			if err != nil || job == nil {
				t.Fatal("rollback blocked by unrelated draft", err)
			}
			plan := job()
			if plan.err != nil || plan.prop.Action != "rollback" || c.ready.SkillName != "delivery" {
				t.Fatal(plan.err)
			}
			hash, _ := curation.WorkspaceHash(c.workspace)
			tags, err := curation.Load(c.reviewRoot, hash, c.sess.ID())
			if err != nil || len(tags) != 0 {
				t.Fatal("automatic save attributed to human")
			}
		} else if len(q.More) != 1 || strings.Contains(string(body), "Check queue.") || c.pending != 2 {
			t.Fatal("unexpected write", tc, line)
		}
	}
}

// A process may stop after publishing the journal but before clearing its
// checkpoint. Only the exact committed revision should disappear on restore.
func TestRecoverAutomaticMergeWithoutReapplying(t *testing.T) {
	c, _, turn := continuousFixture(t)
	c.reviewRoot = filepath.Join(c.workspace, "library", ".workspaces", "test")
	_, err := learn.Apply(c.reviewRoot, "", &learn.Proposal{Action: "create", SkillName: "job-trace", Description: "Inspect jobs", MarkdownBody: "- Check events."})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := discoverAllSkills(c.workspace, "", c.reviewRoot)
	if err != nil {
		t.Fatal(err)
	}
	c.catalog.Replace(entries)
	on := true
	c.cfg.AutoMerge, c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on, &on
	p := &taskModel{stubProvider{"mock", "runtime"}, []string{goalReview, `{"proposals":[` + mergeDraft + "]}", decisionKeep, "invalid", "invalid"}}
	if err = c.sess.SwitchProvider(p); err != nil {
		t.Fatal(err)
	}
	line := c.receive(c.automatic(t.Context(), &turn)())
	q, err := c.storedReview()
	if err != nil || q == nil || q.State != "pending" || len(q.More) != 1 || !strings.Contains(line, "partial review") || c.lastMerge != "" {
		t.Fatal("partial review must remain a draft", line, err)
	}
	if _, err = q.ApplyAutomatic(c.reviewRoot, ""); err != nil {
		t.Fatal(err)
	}
	c.clear()
	rest, err := c.storedReview()
	if err != nil || rest == nil || rest.State != "failed" || len(rest.More) != 0 {
		t.Fatal("re-offered committed revision or lost sibling failure", rest, err)
	}
}
