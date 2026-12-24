package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestFeedbackAfterDeniedSiblingAndTargetedReview(t *testing.T) {
	c, p, turn := newLearningFixture(t)
	root := t.TempDir()
	dir := filepath.Join(root, "example")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: example\ndescription: Retry investigation\n---\nRead the previous log.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	ss, err := skill.Discover(".", root)
	if err != nil || len(ss) != 1 {
		t.Fatal(ss, err)
	}
	c.catalog.Replace(ss)
	c.feedback, err = learn.NewFeedback(root, root, c.catalog)
	if err != nil {
		t.Fatal(err)
	}
	read := versionedSkillTool(tool.ToolDef{Handler: func(context.Context, json.RawMessage) (string, error) {
		return "# Skill: example\n# Source: fixture\n\n" + body, nil
	}}, nil)
	stamped, err := read.Handler(t.Context(), nil)
	rev := skill.Revision([]byte(body))
	if err != nil || !strings.HasPrefix(stamped, "# Revision: "+rev+"\n") {
		t.Fatal(stamped, err)
	}
	turn.DeniedCalls = 1
	turn.Skills = []skill.Use{{Name: "example", Version: rev, Suggested: true, Requested: true, Read: true, Complete: true, ReadStep: 1}}
	if !strings.Contains(c.observe(&turn), "example · read") || c.automatic(t.Context(), &turn) != nil {
		t.Fatal("lost read or learned from denial")
	}
	for _, args := range []string{"--stats", "--timeline example"} {
		job, info, err := c.command(t.Context(), args, root, "")
		if job != nil || err != nil || !strings.Contains(info, "read 1") {
			t.Fatal(info, err)
		}
	}
	job, _, err := c.command(t.Context(), "--feedback example helpful", root, "")
	if err != nil || job != nil || len(p.requests) != 2 {
		t.Fatal("unexpected model call", err)
	}
	if _, _, err := c.command(t.Context(), "--feedback example stale", root, ""); err == nil {
		t.Fatal("rated twice")
	}
	turn.DeniedCalls = 0
	c.observe(&turn)
	job, _, err = c.command(t.Context(), "--feedback example stale Only the new log has retries", root, "")
	if err != nil || job == nil {
		t.Fatal(err)
	}
	// Fixture provider proposes a different skill. A targeted review must reject it.
	if result := job(); result.err == nil || !strings.Contains(result.err.Error(), "feedback target changed") {
		t.Fatal(result.err)
	}
	if info, err := c.feedback.Report("example"); err != nil || !strings.Contains(info, "mixed feedback") {
		t.Fatal(info, err)
	}
	c.observe(&turn)
	next, err := c.sess.RunTurn(t.Context(), "我上次说过，先核实最新记录")
	if err != nil {
		t.Fatal(err)
	}
	c.observe(&next)
	if info, _ := c.feedback.Report(""); !strings.Contains(info, "reminders 1") || c.target != "example" {
		t.Fatal(info, c.target)
	}
	c.clear()
	if c.recent != nil || c.target != "" {
		t.Fatal("feedback survived reset")
	}
}

func TestRestoredFeedbackLabelsAndInvalidation(t *testing.T) {
	root := t.TempDir()
	applied, err := learn.Apply(root, "", &learn.Proposal{Action: "create", SkillName: "example", Description: "Trace a batch", MarkdownBody: "Read the trace."})
	if err != nil {
		t.Fatal(err)
	}
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	catalog := skill.NewCatalog(skills)
	feedback, err := learn.NewFeedback(root, root, catalog)
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := curation.WorkspaceHash(root)
	for _, verdict := range []string{"stale", "misleading", "helpful", "irrelevant", "warning"} {
		t.Run(verdict, func(t *testing.T) {
			store, id, err := agent.NewDailyStore(filepath.Join(t.TempDir(), "sessions"))
			if err != nil {
				t.Fatal(err)
			}
			q := provider.NewUserMessage("inspect a failed batch")
			a := provider.Message{Role: provider.RoleAssistant, Content: "reviewed"}
			used := skill.Use{Name: "example", Version: applied.Revision, Read: true}
			for _, e := range []agent.SessionEvent{{Type: agent.EventMeta, SessionID: id}, {Type: agent.EventMessage, Message: &q, Origin: agent.OriginUser}, {Type: agent.EventMessage, Message: &a}, {Type: agent.EventTurn, Turn: &agent.TurnTrace{Seq: 1, Skills: []skill.Use{used}}}} {
				if err := store.Append(e); err != nil {
					t.Fatal(err)
				}
			}
			s, err := agent.NewSession(agent.SessionConfig{Store: store, Provider: &stubProvider{"fixture", "mock"}, Registry: tool.NewRegistry()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			l := &learningController{reviewRoot: root, workspace: root, feedback: feedback, sess: s, catalog: catalog}
			l.restoreRecent()
			file, _ := l.reviewFile()
			if err = file.Save(&learn.Review{State: "pending", Mode: learn.Context, Digest: "fixture", Candidate: &learn.Proposal{Action: "create", SkillName: "example"}}); err != nil {
				t.Fatal(err)
			}
			vote := verdict
			if verdict == "warning" {
				vote = "helpful"
				if err = os.Symlink(store.Path(), filepath.Join(root, ".curation", hash, id+".jsonl")); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"--feedback", "example", vote, "private note"}
			job, msg, err := l.rate(t.Context(), args)
			if err != nil || job != nil {
				t.Fatal(msg, err)
			}
			if verdict == "warning" {
				if !strings.Contains(msg, "curation warning") {
					t.Fatal(msg)
				}
				return
			}
			pending, err := file.Load()
			negative := vote == "stale" || vote == "misleading"
			if err != nil || (pending == nil) != negative {
				t.Fatal(pending, err)
			}
			labels, err := curation.Load(root, hash, id)
			if err != nil {
				t.Fatal(err)
			}
			if verdict == "irrelevant" {
				if len(labels) != 0 {
					t.Fatal(labels)
				}
				return
			}
			if len(labels) != 1 || labels[0].Verdict != vote || labels[0].SkillVersion != used.Version || labels[0].NoteHash == "" || (labels[0].Kind == curation.Negative) != negative {
				t.Fatal(labels)
			}
			l.restoreRecent()
			if _, _, err := l.rate(t.Context(), args); err == nil {
				t.Fatal("double counted vote")
			}
		})
	}
}
