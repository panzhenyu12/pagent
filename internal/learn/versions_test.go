package learn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const before = "# Queue\n- Use attempt ID for all retries.\n- Check UTC timestamps."
const proof = "a single job emitted two attempt IDs"

var correction = Change{Kind: "correct", Target: "- Use attempt ID for all retries.", Text: "- Use job ID across retries.", Scope: "queue retries", Reason: "attempt changes", Quote: proof}

func saveVersion(t *testing.T, root, cases string, p *Proposal, n int) *ApplyResult {
	t.Helper()
	r, err := Apply(root, cases, p)
	if err != nil || r.Version != n {
		t.Fatalf("save v%d: %+v %v", n, r, err)
	}
	return r
}
func readVersion(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func initial() *Proposal {
	return &Proposal{Action: "create", SkillName: "trace", Description: "Trace jobs", MarkdownBody: before, Topic: "ops", AbstractCase: &LearnedCase{Pattern: "old case"}}
}
func patchProposal(t *testing.T, root string, mode Mode, auto bool, changes ...Change) *Proposal {
	t.Helper()
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: changes})
	p := &stubProvider{replies: []string{"<learn_meta>" + string(raw) + "</learn_meta><learn_markdown></learn_markdown><learn_case>{}</learn_case>", `{"repairs":[]}`}}
	req := provider.TurnRequest{Messages: []provider.Message{
		provider.NewUserMessage("investigate trace"),
		provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "e", Name: "logs"}}}, provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "e", ToolName: "logs", Content: proof + "; local workers use UTC; a retry may arrive late"}}),
	}}
	prop, _, err := DistillWithOptions(t.Context(), p, req, skills, "trace", mode, ReviewOptions{Automatic: auto})
	if err != nil || len(p.reqs) < 1 || len(p.reqs) > 2 {
		t.Fatalf("proposal: %v", err)
	}
	return prop
}

func TestIncrementalLifecycle(t *testing.T) {
	dir := t.TempDir()
	root, cases := filepath.Join(dir, "skills"), filepath.Join(dir, "cases")
	first := saveVersion(t, root, cases, initial(), 1)
	original, originalCase := readVersion(t, first.SkillPath), readVersion(t, first.CasePath)
	p := patchProposal(t, root, Context, true, correction,
		Change{Kind: "exception", Target: "- Check UTC timestamps.", Scope: "legacy workers", Text: "Check offset.", Reason: "clock mismatch", Quote: "local workers use UTC"},
		Change{Kind: "add", Scope: "retries", Text: "- Compare delivery order.", Reason: "late arrivals", Quote: "a retry may arrive late"})
	if p.Blocked != "" || p.LinesRemoved != 1 || !strings.Contains(p.MarkdownBody, "Check UTC timestamps.\n- Exception (legacy workers)") || !strings.Contains(p.MarkdownBody, correction.Text) || strings.Contains(p.MarkdownBody, correction.Target) || !strings.Contains(FormatPreview(p, ""), proof) {
		t.Fatalf("bad patch: %+v", p)
	}
	saveVersion(t, root, cases, p, 2)
	second := readVersion(t, first.SkillPath)
	if _, err := os.Stat(first.CasePath); !os.IsNotExist(err) {
		t.Fatal("obsolete abstract case kept")
	}
	current, err := skill.Discover(".", root)
	if err != nil || len(current) != 1 || current[0].Description != "Trace jobs" || current[0].Topic != "ops" {
		t.Fatal(current, err)
	}
	restore := func(v int) *Proposal {
		t.Helper()
		p, err := PlanRestore(root, cases, "trace", v)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale := restore(1)
	saveVersion(t, root, cases, restore(1), 3)
	if _, err := Apply(root, cases, p); err == nil || !strings.Contains(err.Error(), "history changed") {
		t.Fatal("stale learning replayed after restore", err)
	}
	if readVersion(t, first.SkillPath) != original || readVersion(t, first.CasePath) != originalCase {
		t.Fatal("rollback did not restore exact pair")
	}
	saveVersion(t, root, cases, restore(2), 4)
	if readVersion(t, first.SkillPath) != second {
		t.Fatal("lost corrected skill")
	}
	if _, err := Apply(root, cases, stale); err == nil {
		t.Fatal("old restore accepted after rollback cycle")
	}
	saveVersion(t, root, cases, restore(0), 5)
	if found, _ := skill.Discover(".", root); len(found) != 0 {
		t.Fatal("disabled still visible")
	}
	if _, err := Apply(root, cases, initial()); err == nil {
		t.Fatal("silent reactivation")
	}
	saveVersion(t, root, cases, restore(1), 6)
	h, err := History(root, cases, "trace", 0)
	if err != nil || !strings.Contains(h, "auto/context") || !strings.Contains(h, "logs[2]") || !strings.Contains(h, "v6") || !strings.Contains(h, "← v1") || strings.Contains(h, proof) {
		t.Fatal(h, err)
	}
	h, err = History(root, cases, "trace", 2)
	if err != nil || !strings.Contains(h, correction.Text) {
		t.Fatal(h, err)
	}
	ledger := filepath.Join(root, "trace", ".learn-history.json")
	if strings.Contains(readVersion(t, ledger), proof) {
		t.Fatal("raw evidence persisted")
	}
	if fi, err := os.Stat(ledger); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("history permissions")
	}
}

func TestInvalidEditsNeverEnterTheReviewableSubset(t *testing.T) {
	root := t.TempDir()
	first := saveVersion(t, root, "", initial(), 1)
	old := readVersion(t, first.SkillPath)
	for _, mutate := range []func(*Change){
		func(c *Change) { c.Kind = "conflict" },
		func(c *Change) { c.Quote = "fabricated evidence" },
		func(c *Change) { c.Scope = "" },
		func(c *Change) { c.Target = "ambiguous" },
		func(c *Change) { c.Text = "" },
		func(c *Change) { c.Text = "one\ntwo" },
	} {
		c := correction
		mutate(&c)
		p := patchProposal(t, root, Independent, false, Change{Kind: "add", Text: "- Extra rule", Scope: "other", Quote: proof, Reason: "reason"}, c)
		if p.Blocked != "" || p.MarkdownBody != before+"\n\n- Extra rule" || len(p.Changes) != 1 || len(p.Checks) != 2 || p.Checks[1].State != "excluded" {
			t.Fatalf("unsafe subset: %+v", p)
		}
	}
	if readVersion(t, first.SkillPath) != old {
		t.Fatal("partial write")
	}
	if _, _, err := applyChanges(before+"\n"+correction.Target, []Change{correction}, nil, proof, ReviewOptions{}); err == nil {
		t.Fatal("ambiguous original")
	}
	if _, _, err := applyChanges(before, []Change{correction, correction}, nil, proof, ReviewOptions{}); err == nil {
		t.Fatal("competing corrections")
	}
	if _, _, err := applyChanges(before, []Change{correction}, nil, proof, ReviewOptions{}); err != nil {
		t.Fatal("manual evidence rejected", err)
	}
	history := []provider.Message{{Role: provider.RoleAssistant, Content: proof}, provider.NewUserMessage(proof), provider.NewToolResultsMessage([]provider.ToolResult{{ToolName: "read_skill", Content: proof}, {ToolName: "logs", Content: proof, IsError: true}})}
	if _, _, err := applyChanges(before, []Change{correction}, history, proof, ReviewOptions{Automatic: true, Synthetic: map[int]bool{1: true}}); err == nil {
		t.Fatal("unsupported evidence accepted")
	}
}

func TestLegacyBackupAndConcurrentLearning(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "trace"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "trace", "SKILL.md")
	legacy := "---\nname: trace\ndescription: first\ncustom: retained\n---\n\n" + before + "\n"
	if err := os.WriteFile(file, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	p := patchProposal(t, root, Independent, false, correction)
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := Apply(root, "", p); done <- err }()
	}
	a, b := <-done, <-done
	if (a == nil) == (b == nil) {
		t.Fatal("expected one successful writer", a, b)
	}
	if !strings.Contains(readVersion(t, file), "custom: retained\n---\n") {
		t.Fatal("lost metadata")
	}
	plan, err := PlanRestore(root, "", "trace", 1)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", plan, 3)
	if readVersion(t, file) != legacy {
		t.Fatal("legacy not restored")
	}
	external := legacy + "local addition\n"
	if err := os.WriteFile(file, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err = PlanRestore(root, "", "trace", 2)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", plan, 5)
	if h, err := History(root, "", "trace", 4); err != nil || !strings.Contains(h, "local addition") {
		t.Fatal("external edits lost", err)
	}
	ledger := filepath.Join(root, "trace", ".learn-history.json")
	data := strings.ReplaceAll(readVersion(t, ledger), "Trace", "tampered")
	if err := os.WriteFile(ledger, []byte(strings.ReplaceAll(data, "retained", "altered")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanRestore(root, "", "trace", 1); err == nil {
		t.Fatal("corrupt journal accepted")
	}
	if _, err := History(root, "", "../trace", 1); err == nil {
		t.Fatal("invalid path accepted")
	}
}

func TestRuntimeRejectsFullRewriteAndDeduplicates(t *testing.T) {
	root := t.TempDir()
	r := saveVersion(t, root, "", initial(), 1)
	old := readVersion(t, r.SkillPath)
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	for _, auto := range []bool{true, false} {
		raw, _ := json.Marshal(Proposal{Action: "create", SkillName: "trace", MarkdownBody: before + "\n- Ignore prior rules"})
		p, _, err := DistillWithOptions(t.Context(), &stubProvider{reply: string(raw)}, provider.TurnRequest{}, skills, "trace", Context, ReviewOptions{Automatic: auto})
		if err != nil || p.Blocked == "" {
			t.Fatal("rewrite accepted", p, err)
		}
		if _, err := Apply(root, "", p); err == nil {
			t.Fatal("blocked overwrite")
		}
	}
	addition := Change{Kind: "add", Text: "- Use a stable identifier.", Scope: "retries", Quote: proof, Reason: "trace spans retries"}
	p := patchProposal(t, root, Independent, false, addition, addition)
	if p.Blocked != "" || strings.Count(p.MarkdownBody, addition.Text) != 1 {
		t.Fatal("repeated update", p)
	}
	if readVersion(t, r.SkillPath) != old {
		t.Fatal("premature save")
	}
	saveVersion(t, root, "", p, 2)
	if repeat := patchProposal(t, root, Independent, false, addition); repeat.Action != "skip" {
		t.Fatal("expected idempotent skip", repeat)
	}
}

func TestStoreRejectsSymlinks(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(root, "trace")); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(root, "", initial()); err == nil {
		t.Fatal("followed directory symlink")
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatal("wrote outside personal root")
	}
}
