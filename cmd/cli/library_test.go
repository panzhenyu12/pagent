package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness/substrate"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestManageSkillsOfflineAndWorkspaceIsolation(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	base := filepath.Join(t.TempDir(), "lib")
	run := func(w string, flags ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := manageSkills(append([]string{"-learn-dir", base, "-root", w}, flags...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	cases := filepath.Join(filepath.Dir(base), "learned_cases")
	dirA, ca, err := scopedLibrary(base, cases, a, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	dirB, cb, err := scopedLibrary(base, cases, b, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"private-note", "guide"} {
		_, err := learn.Apply(dirA, ca, &learn.Proposal{Action: "create", SkillName: name, Description: name + " description", MarkdownBody: "- Example."})
		if err != nil {
			t.Fatal(err)
		}
	}
	if run(b, "list") != "" || !strings.Contains(run(a, "share", "guide"), "Preview") || run(b) != "" {
		t.Fatal("preview published private metadata")
	}
	run(a, "-apply", "share", "guide")
	if got := run(b); !strings.Contains(got, "shared\tguide") || strings.Contains(got, "private-note") {
		t.Fatal(got)
	}
	if got := run(a); !strings.Contains(got, "workspace\tprivate-note") || strings.Count(got, "guide\t") != 1 {
		t.Fatal(got)
	}
	ss, err := discoverAllSkills(b, "", dirB)
	if err != nil || len(ss) != 1 || ss[0].Scope != "shared" || strings.Contains(skill.FormatPromptSection(ss), base) {
		t.Fatal(err, ss)
	}
	read := substrate.ReadSkill(skill.NewCatalog(ss), []string{dirB, learn.SharedDir(dirB)})
	get := func(name string) error {
		_, err := read.Handler(t.Context(), json.RawMessage(`{"name":"`+name+`"}`))
		return err
	}
	if get("guide") != nil || get("private-note") == nil {
		t.Fatal("read_skill visibility mismatch")
	}
	if _, err := learn.History(dirB, cb, "private-note", 0); err == nil {
		t.Fatal("revealed private history")
	}
	prop, err := learn.PlanRestore(dirB, cb, "guide", 0)
	if err != nil || !strings.Contains(previewTarget(dirB, prop), "SHARED") {
		t.Fatal("missing shared warning", err)
	}
	run(a, "-apply", "unshare", "guide")
	if get("guide") == nil || run(b) != "" {
		t.Fatal("stale catalog can still read guide")
	}
	if _, err := learn.Apply(dirB, cb, prop); err == nil {
		t.Fatal("stale management request succeeded")
	}
	if _, err := os.Stat(filepath.Join(dirB, "guide")); !os.IsNotExist(err) {
		t.Fatal("stale approval created a private fork")
	}
}

func TestImportPersonalSnapshot(t *testing.T) {
	base := filepath.Join(t.TempDir(), "lib")
	w := t.TempDir()
	if _, err := learn.Apply(base, "", &learn.Proposal{Action: "create", SkillName: "demo", Description: "old", MarkdownBody: "- Old guide."}); err != nil {
		t.Fatal(err)
	}
	args := []string{"-learn-dir", base, "-root", w}
	var out bytes.Buffer
	if err := manageSkills(args, &out); err != nil || out.Len() != 0 {
		t.Fatal("legacy implicitly visible", err)
	}
	if err := manageSkills(append(args, "-apply", "import", "demo"), &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := manageSkills(args, &out); err != nil || !strings.Contains(out.String(), "workspace\tdemo") {
		t.Fatal(err, out.String())
	}
}

func TestSharedLibraryCannotAliasPrivateDirectory(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, ".shared")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := scopedLibrary(root, t.TempDir(), workspace, "workspace"); err == nil {
		t.Fatal("accepted a redirected shared library")
	}
}

func TestProjectSkillsInventoryAndSync(t *testing.T) {
	c, _, _ := continuousFixture(t)
	work := t.TempDir()
	lib := filepath.Join(t.TempDir(), "personal")
	private, cases, err := scopedLibrary(lib, filepath.Join(filepath.Dir(lib), "learned_cases"), work, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	run := func(action ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := manageSkills(append([]string{"-learn-dir", lib, "-root", work}, action...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	path := filepath.Join(work, "skills", "package", "SKILL.md")
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const upstream = "---\nname: job-trace\ndescription: Track events\n---\n\n- Check events.\n"
	if err = os.WriteFile(path, []byte(upstream), 0600); err != nil {
		t.Fatal(err)
	}
	if got := run("list"); !strings.Contains(got, "project\tjob-trace") || !strings.Contains(got, "external\tskills/package/SKILL.md") || run("-skills=", "list") != "" {
		t.Fatal(got)
	}
	ss, err := discoverAllSkills(work, "skills", private)
	if err != nil {
		t.Fatal(err)
	}
	model := &taskModel{stubProvider{"mock", "runtime"}, []string{mergeDraft, `{"decision":"merge","summary":"check both","edits":[{"before":"- Check events.","after":"- Check all events.","quote":"Check all events."}]}`}}
	p, _, err := learn.DistillWithOptions(t.Context(), model, provider.TurnRequest{}, ss, "job-trace tool evidence", learn.Context, learn.ReviewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = learn.Apply(private, cases, p); err != nil {
		t.Fatal(err)
	}
	if got := run("list"); !strings.Contains(got, "workspace\tjob-trace\tv1\tderived") || strings.Count(got, "job-trace") != 1 || run("updates") != "" {
		t.Fatal(got)
	}
	if err = os.WriteFile(path, []byte(strings.Replace(upstream, "Check events.", "Check all events.", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := run("updates"); !strings.Contains(got, "update ") {
		t.Fatal(got)
	}
	ss, err = discoverAllSkills(work, "skills", private)
	if err != nil || len(ss) != 1 || !strings.Contains(skillLabel(ss[0]), "derived") {
		t.Fatal(ss, err)
	}
	c.catalog.Replace(ss)
	c.reviewRoot, c.workspace = private, work
	if err = c.sess.SwitchProvider(model); err != nil {
		t.Fatal(err)
	}
	f, err := c.reviewFile()
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Save(&learn.Review{State: "failed", Mode: learn.Context, Digest: "earlier"}); err != nil {
		t.Fatal(err)
	}
	job, _, err := c.command(t.Context(), "--sync job-trace", private, cases)
	if err != nil {
		t.Fatal(err)
	}
	result := job()
	if result.err != nil || result.prop.Action != "sync" || !strings.Contains(result.prop.Body(), "Check queue.") || result.usage.Output != 42 {
		t.Fatal(result.err, result.prop)
	}
	synced, err := learn.Apply(private, cases, result.prop)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.afterApproval(result.prop, synced); err != nil {
		t.Fatal(err)
	}
	if q, err := c.storedReview(); err != nil || q == nil || q.Digest != "earlier" {
		t.Fatal("unrelated checkpoint lost", err)
	}
	if got := run("list"); !strings.Contains(got, "v2\tderived") || run("updates") != "" {
		t.Fatal(got)
	}
}

func TestSearchAndBuiltinGuide(t *testing.T) {
	cat := skill.NewCatalog(skill.WithGuide([]skill.Skill{{Name: "events", Scope: "workspace", Topic: "records", Description: "Compare clocks", AbsPath: "not-a-public-path"}}))
	search := searchSkillsTool(cat)
	got, err := search.Handler(t.Context(), json.RawMessage(`{"query":"CLOCKS"}`))
	if err != nil || !strings.Contains(got, "events [workspace]") || strings.Contains(got, "not-a-public-path") || strings.Contains(got, "builtin") {
		t.Fatal(err, got)
	}
	read := substrate.ReadSkill(cat, nil)
	got, err = read.Handler(t.Context(), json.RawMessage(`{"name":"pagent-skill-guide"}`))
	if err != nil || !strings.Contains(got, "Prefer improving an existing method") {
		t.Fatal(err, got)
	}
	cat.Replace(skill.WithGuide(nil))
	got, err = search.Handler(t.Context(), json.RawMessage(`{}`))
	if err != nil || strings.Contains(got, "events") || !strings.Contains(got, "[builtin]") {
		t.Fatal("stale search", err, got)
	}
}

func TestManageCommandKeepsReviewQueue(t *testing.T) {
	c, _, _ := continuousFixture(t)
	ss := c.catalog.List()
	ss[0].Scope = "workspace"
	c.catalog.Replace(ss)
	p := &taskModel{stubProvider{"mock", "runtime"}, []string{`{"inspect":["job-trace"]}`, `{"action":"archive","target":"job-trace","summary":"Stored elsewhere","quote":"Inspect job events"}`}}
	if err := c.sess.SwitchProvider(p); err != nil {
		t.Fatal(err)
	}
	if err := c.replaceQueue(&learn.Review{State: "failed", Mode: learn.Context, Digest: "older"}); err != nil {
		t.Fatal(err)
	}
	job, _, err := c.command(t.Context(), "--manage review superseded material", c.reviewRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	res := job()
	if res.err != nil || res.prop.Action != "disable" || res.mode != learn.Context {
		t.Fatal(res.err)
	}
	if _, err = os.Stat(ss[0].AbsPath); err != nil {
		t.Fatal("changed before approval")
	}
	managed, err := learn.Apply(c.reviewRoot, "", res.prop)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.afterApproval(res.prop, managed); err != nil {
		t.Fatal(err)
	}
	q, err := c.storedReview()
	if err != nil || q == nil || q.Digest != "older" {
		t.Fatal("consumed unrelated review", err)
	}
}
