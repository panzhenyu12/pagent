package main

import (
	"os"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/learn"
)

func TestLearningSuggestionsSeparateFromTaskApproval(t *testing.T) {
	for _, auto := range []bool{false, true} {
		c, _, turn := continuousFixture(t)
		on := true
		c.cfg.TaskReview, c.cfg.ReviewChanges = &on, &on
		ss := c.catalog.List()
		ss[0].Scope = "workspace"
		c.catalog.Replace(ss)
		const tip = `{"issue":"duplicate","action":"revise","target":"job-trace","before":"Two sections overlap","after":"Clarify the scope","evidence":[{"name":"job-trace","quote":"Inspect job events"}]}`
		p := &taskModel{stubProvider{"mock", "runtime"}, []string{goalReview, `{"proposals":[` + createDraft + `],"suggestions":[` + tip + `]}`, decisionKeep, `{"missing":[]}`, `{"action":"revise","target":"job-trace","summary":"Clarify","edits":[{"source":"job-trace","before":"- Inspect job events.","after":"- Inspect job events before retrying.","quote":"Inspect job events"}]}`}}
		if err := c.sess.SwitchProvider(p); err != nil {
			t.Fatal(err)
		}
		var line string
		if auto {
			result := c.automatic(t.Context(), &turn)()
			line = c.receive(result)
		} else {
			job, err := c.manual(t.Context(), "review job-trace")
			if err != nil {
				t.Fatal(err)
			}
			result := job()
			if result.err != nil {
				t.Fatal(result.err)
			}
			line = learnUsage(result)
		}
		if !strings.Contains(line, "--suggestions") || len(p.replies) != 1 {
			t.Fatal("missed advisory or extra call", line)
		}
		c.clear()
		_, list, err := c.command(t.Context(), "--suggestions", "", "")
		if err != nil || !strings.Contains(list, "Two sections overlap") || !strings.Contains(list, "Clarify the scope") {
			t.Fatal(err, list)
		}
		id := strings.Fields(list)[0]
		r, err := c.storedReview()
		if err != nil || r.Candidate.SkillName != "delivery" || len(r.More) > 0 {
			t.Fatal("mixed task and suggestion", err)
		}
		_, status, err := c.command(t.Context(), "--status", "", "")
		if err != nil || !strings.Contains(status, id) {
			t.Fatal("missing suggestion after restart", err)
		}
		if auto {
			if _, _, err = c.command(t.Context(), "--manage "+id, c.reviewRoot, ""); err != nil {
				t.Fatal("unrelated pending draft blocked preview", err)
			}
			if _, _, err = c.command(t.Context(), "--dismiss "+id, "", ""); err != nil {
				t.Fatal(err)
			}
			q, err := c.storedReview()
			if err != nil || q == nil || q.Candidate.SkillName != "delivery" {
				t.Fatal("lost task")
			}
			if _, _, err = c.command(t.Context(), "--dismiss "+id, "", ""); err == nil {
				t.Fatal("dismissed twice")
			}
			continue
		}
		saved, err := learn.Apply(c.reviewRoot, "", r.Candidate)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.afterApproval(r.Candidate, saved); err != nil {
			t.Fatal(err)
		}
		job, _, err := c.command(t.Context(), "--manage "+id, c.reviewRoot, "")
		if err != nil {
			t.Fatal(err)
		}
		result := job()
		if result.err != nil || result.prop.Action != "revise" || len(p.replies) != 0 {
			t.Fatal(result.err)
		}
		raw, err := os.ReadFile(ss[0].AbsPath)
		if err != nil || strings.Contains(string(raw), "before retrying") {
			t.Fatal("unapproved edit")
		}
		applied, err := learn.Apply(c.reviewRoot, "", result.prop)
		if err != nil || applied.Version != 2 {
			t.Fatal(err)
		}
		if _, _, err = c.command(t.Context(), "--manage "+id, c.reviewRoot, ""); err == nil {
			t.Fatal("stale suggestion active")
		}
	}
}
