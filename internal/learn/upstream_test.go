package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const projectGuide = "---\nname: trace\ndescription: Trace jobs\n---\n\n" + before + "\n"
const syncAnswer = `{"decision":"merge","summary":"Use the new clock while retaining the job override.","edits":[{"before":"- Check UTC timestamps.","after":"- Compare UTC event times.","quote":"Compare UTC event times."}]}`

func upstreamFixture(t *testing.T) (string, string, skill.Skill) {
	t.Helper()
	root, cases, _, _ := libraryPaths(t)
	project := t.TempDir()
	path := filepath.Join(project, "package", "SKILL.md")
	if err := replaceLocal(path, projectGuide); err != nil {
		t.Fatal(err)
	}
	patch := patchProposal(t, project, Context, true, correction)
	patch.memory.Cases = []Case{{Title: "Delivery", Clue: "late job", Turn: "event", Check: "time"}}
	// Persist and restore a pending override before its first approval.
	f, err := NewReviewFile(root, t.TempDir(), "work")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Save(&Review{State: "pending", Mode: Context, Candidate: patch, Digest: "snapshot"}); err != nil {
		t.Fatal(err)
	}
	restored, err := f.Load()
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, cases, restored.Candidate, 1)
	local, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	ext, err := skill.Discover(".", project)
	if err != nil {
		t.Fatal(err)
	}
	local[0].Scope = "workspace"
	ext[0].Scope = "project"
	all := SortedUniqueSkills(local, ext)
	if len(all) != 1 || all[0].Project == nil {
		t.Fatal("project source lost")
	}
	return root, cases, all[0]
}

func TestUpstreamThreeWayAndAncestry(t *testing.T) {
	root, cases, item := upstreamFixture(t)
	model := &stubProvider{reply: syncAnswer}
	req := provider.TurnRequest{SystemPrompt: "hidden", Messages: []provider.Message{provider.NewUserMessage("private conversation")}, Tools: []provider.ToolSpec{{Name: "local"}}, WebSearch: true, MaxTokens: 5678, ThinkingLevel: provider.ThinkingMedium}
	plan := func() *Proposal {
		t.Helper()
		prop, u, err := PlanSync(t.Context(), model, req, root, cases, item)
		if err != nil || prop.Action == "sync" && u.Output != 80 {
			t.Fatal(err, u)
		}
		return prop
	}
	if plan().Action != "skip" || len(model.reqs) != 0 {
		t.Fatal("unchanged project billed")
	}
	orig := readVersion(t, item.AbsPath)
	if !strings.Contains(orig, correction.Text) {
		t.Fatal(orig)
	}
	newer := strings.Replace(projectGuide, "Check UTC timestamps.", "Compare UTC event times.", 1)
	if err := replaceLocal(item.Project.AbsPath, newer); err != nil {
		t.Fatal(err)
	}
	info, err := InspectSkill(item)
	if err != nil || info.Kind != "derived" || !strings.HasPrefix(info.Status, "update ") {
		t.Fatal(info, err)
	}
	p := plan()
	r := model.lastReq
	if !r.DisableToolUse || len(r.Tools) != 0 || r.WebSearch || r.SystemPrompt != "" || r.ThinkingLevel != req.ThinkingLevel || r.MaxTokens != req.MaxTokens || len(r.Messages) != 1 || strings.Contains(r.Messages[0].Content, "private conversation") {
		t.Fatal("wrong review settings")
	}
	for _, s := range []string{correction.Text, "Compare UTC event times.", correction.Target} {
		if !strings.Contains(r.Messages[0].Content, s) {
			t.Fatal("missing version", s)
		}
	}
	if p.Action != "sync" || !strings.Contains(p.Body(), correction.Text) || !strings.Contains(p.Body(), "Compare UTC event times.") || orig != readVersion(t, item.AbsPath) {
		t.Fatal("unexpected sync preview")
	}
	saveVersion(t, root, cases, p, 2)
	if plan().Action != "skip" || readVersion(t, item.Project.AbsPath) != newer || len(Cases(root, item)) != 1 {
		t.Fatal("upstream modified or case lost")
	}
	if _, err := Apply(root, cases, p); err == nil {
		t.Fatal("duplicate approval succeeded")
	}
	localEdit := patchProposal(t, root, Context, true, Change{Kind: "add", Text: "- Check late rows.", Quote: proof, Reason: "retry", Scope: "jobs"})
	saveVersion(t, root, cases, localEdit, 3)
	if info, err := InspectSkill(item); err != nil || info.Status != "current" || info.Version != "v3" {
		t.Fatal(info, err)
	}
	undo, err := PlanRestore(root, cases, item.Name, 1)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, cases, undo, 4)
	if info, err := InspectSkill(item); err != nil || !strings.HasPrefix(info.Status, "update ") || info.Version != "v4" {
		t.Fatal(info, err)
	}
	h, err := History(root, cases, item.Name, 0)
	if err != nil || !strings.Contains(h, "← v1") || !strings.Contains(h, skill.Revision([]byte(newer))) || !strings.Contains(h, skill.Revision([]byte(projectGuide))) {
		t.Fatal(h, err)
	}
}

func TestUpstreamNoUnreviewedReplacement(t *testing.T) {
	root, cases, item := upstreamFixture(t)
	prev := readVersion(t, item.AbsPath)
	model := &stubProvider{reply: syncAnswer}
	plan := func() (*Proposal, error) {
		p, _, err := PlanSync(t.Context(), model, provider.TurnRequest{}, root, cases, item)
		return p, err
	}
	if err := replaceLocal(item.Project.AbsPath, projectGuide+"- Compare UTC event times.\n"); err != nil {
		t.Fatal(err)
	}
	p, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	if err = replaceLocal(item.Project.AbsPath, projectGuide+"- Another change.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err = Apply(root, cases, p); err == nil {
		t.Fatal("accepted stale upstream")
	}
	for _, reply := range []string{syncAnswer, `{"decision":"merge","summary":"empty"}`, `{"decision":"merge","summary":"wrong name","edits":[{"before":"name: trace","after":"name: other","quote":"Another change."}]}`, `{"decision":"keep","summary":"bad","edits":[{}]}`} {
		model.reply = reply
		if _, err := plan(); err == nil {
			t.Fatal("unverified edit accepted", reply)
		}
	}
	model.reply = `{"decision":"conflict","summary":"incompatible versions"}`
	if p, err = plan(); err != nil || p.Action != "skip" || readVersion(t, item.AbsPath) != prev {
		t.Fatal(p, err)
	}
	model.reply = `{"decision":"keep","summary":"retain local behavior"}`
	p, err = plan()
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, cases, p, 2)
	if info, err := InspectSkill(item); err != nil || info.Status != "current" || readVersion(t, item.AbsPath) != prev {
		t.Fatal(info, err)
	}
	if _, err := PlanRestore(root, cases, item.Name, 1); err != nil {
		t.Fatal("rollback to identical text with different parent", err)
	}
	other := filepath.Join(t.TempDir(), "trace", "SKILL.md")
	if err := replaceLocal(other, projectGuide); err != nil {
		t.Fatal(err)
	}
	item.Project.AbsPath = other
	calls := len(model.reqs)
	if _, err := plan(); err == nil || len(model.reqs) != calls {
		t.Fatal("accepted a same-name foreign source")
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
}

func TestUpstreamEditsUseFrozenAnchors(t *testing.T) {
	for _, edits := range [][]syncEdit{
		{{Before: "one", Quote: "valid"}},
		{{Before: "two", Quote: "valid"}, {Before: "wo", Quote: "valid"}},
		{{Before: "two", After: "new", Quote: "valid"}, {Before: "new", Quote: "valid"}},
	} {
		if _, err := applySyncEdits("one two one", "valid", "now", edits); err == nil {
			t.Fatal("ambiguous or overlapping edit")
		}
	}
}

func TestLinkHistoricalOverride(t *testing.T) {
	root, cases, item := upstreamFixture(t)
	st, err := openExisting(root, cases, item.Name, true)
	if err != nil {
		t.Fatal(err)
	}
	st.journal.Bases = nil
	st.journal.Versions[0].Content.Markdown = projectGuide + "- Personal note.\n"
	if err = st.writeHistory(); err != nil {
		t.Fatal(err)
	}
	st.lock.Close()
	original := readVersion(t, item.AbsPath)
	history := readVersion(t, st.history)
	if _, err = LinkProject(root, cases, item, false); err != nil || readVersion(t, st.history) != history {
		t.Fatal("preview wrote history", err)
	}
	if err = replaceLocal(item.Project.AbsPath, projectGuide+"- Not original.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err = LinkProject(root, cases, item, true); err == nil {
		t.Fatal("linked by name alone")
	}
	if err = replaceLocal(item.Project.AbsPath, projectGuide); err != nil {
		t.Fatal(err)
	}
	if _, err = LinkProject(root, cases, item, true); err != nil {
		t.Fatal(err)
	}
	if got, err := InspectSkill(item); err != nil || got.Kind != "derived" || got.Status != "current" {
		t.Fatal(got, err)
	}
	if _, err = LinkProject(root, cases, item, true); err == nil || original != readVersion(t, item.AbsPath) {
		t.Fatal("overwrote a link or body")
	}
}
