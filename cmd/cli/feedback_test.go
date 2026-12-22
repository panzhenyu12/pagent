package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/learn"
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
	}})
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
