package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/skill"
)

func libraryPaths(t *testing.T) (string, string, string, string) {
	dir := t.TempDir()
	work := func(kind, w string) string { return filepath.Join(dir, kind, ".workspaces", w) }
	return work("skills", "a"), work("cases", "a"), work("skills", "b"), work("cases", "b")
}

func TestLibraryShareEditAndRestore(t *testing.T) {
	a, ca, b, cb := libraryPaths(t)
	first := initial()
	first.memory.Cases = []Case{{Title: "Delay", Clue: "late work", Turn: "pending", Check: "time"}}
	v := saveVersion(t, a, ca, first, 1)
	old, oldCase := readVersion(t, v.SkillPath), readVersion(t, v.CasePath)
	manage := func(action string, apply bool) string {
		t.Helper()
		msg, err := ManageLibrary(a, ca, action, "trace", apply)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	if msg := manage("share", false); !strings.Contains(msg, "all workspaces") || readVersion(t, v.SkillPath) != old {
		t.Fatal(msg)
	}
	if _, err := os.Stat(SharedDir(a)); !os.IsNotExist(err) {
		t.Fatal("preview wrote a directory")
	}
	stale := patchProposal(t, a, Context, true, correction)
	manage("share", true)
	if _, err := Apply(a, ca, stale); err == nil {
		t.Fatal("stale private draft wrote to shared store")
	}
	if _, err := Apply(b, cb, initial()); err == nil {
		t.Fatal("new private draft shadowed an active shared skill")
	}
	shared := SharedDir(b)
	s, err := skill.Discover(".", shared)
	if err != nil || len(s) != 1 || len(Cases(b, s[0])) != 1 {
		t.Fatal(err, s)
	}
	if _, err := os.Stat(v.SkillPath); !os.IsNotExist(err) {
		t.Fatal("left private fork")
	}
	edit := patchProposal(t, shared, Context, true, correction)
	file, err := NewReviewFile(b, t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Save(&Review{State: "pending", Candidate: edit, Mode: Context, Count: 1, Digest: "abc"}); err != nil {
		t.Fatal(err)
	}
	q, err := file.Load()
	if err != nil {
		t.Fatal(err)
	}
	v2 := saveVersion(t, b, cb, q.Candidate, 2)
	if v2.SkillPath != s[0].AbsPath || !strings.Contains(readVersion(t, v2.SkillPath), correction.Text) {
		t.Fatal("forked instead of revising")
	}
	if _, err = Apply(a, ca, edit); err == nil {
		t.Fatal("stale cross-workspace edit succeeded")
	}
	if h, err := History(a, ca, "trace", 0); err != nil || !strings.Contains(h, "2 versions") {
		t.Fatal(h, err)
	}
	disable, err := PlanRestore(a, ca, "trace", 0)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, a, ca, disable, 3)
	restore, err := PlanRestore(b, cb, "trace", 1)
	if err != nil {
		t.Fatal(err)
	}
	v4 := saveVersion(t, b, cb, restore, 4)
	if readVersion(t, v4.SkillPath) != old || readVersion(t, v4.CasePath) != oldCase || len(Cases(b, s[0])) != 1 {
		t.Fatal("shared rollback lost cases")
	}
	manage("unshare", true)
	if readVersion(t, v.SkillPath) != old || readVersion(t, v.CasePath) != oldCase {
		t.Fatal("lost private content")
	}
	if _, err := History(b, cb, "trace", 0); err == nil || len(Cases(b, s[0])) != 0 {
		t.Fatal("revoked material visible")
	}
	if _, err := Apply(b, cb, edit); err == nil {
		t.Fatal("revoked edit accepted")
	}
}

func TestLibraryImportLatestOnly(t *testing.T) {
	a, ca, _, _ := libraryPaths(t)
	base := filepath.Dir(filepath.Dir(a))
	oldCases := filepath.Dir(filepath.Dir(ca))
	p := initial()
	v := saveVersion(t, base, oldCases, p, 1)
	v = saveVersion(t, base, oldCases, patchProposal(t, base, Context, true, Change{Kind: "add", Scope: "jobs", Text: "- Compare times.", Reason: "retry", Quote: proof}), 2)
	existing := readVersion(t, v.SkillPath)
	history := readVersion(t, filepath.Join(base, "trace", historyFile))
	for i := 0; i < 2; i++ {
		if _, err := ManageLibrary(a, ca, "import", "trace", true); err != nil {
			t.Fatal(err)
		}
	}
	if h, err := History(a, ca, "trace", 0); err != nil || !strings.Contains(h, "1 versions") || strings.Contains(h, "v2 ") {
		t.Fatal(h, err)
	}
	if existing != readVersion(t, filepath.Join(a, "trace", "SKILL.md")) || readVersion(t, v.CasePath) != readVersion(t, filepath.Join(ca, "trace.json")) || history != readVersion(t, filepath.Join(base, "trace", historyFile)) {
		t.Fatal("unexpected changes during copy")
	}
	for _, p := range []string{filepath.Join(a, "trace"), filepath.Join(a, "trace", "SKILL.md"), filepath.Join(a, "trace", historyFile), filepath.Join(ca, "trace.json")} {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatal("expected private permissions", err)
		}
	}
	saveVersion(t, a, ca, patchProposal(t, a, Context, true, correction), 2)
	if _, err := ManageLibrary(a, ca, "import", "trace", true); err == nil {
		t.Fatal("overwrote divergent history")
	}
	if _, err := os.Stat(filepath.Join(ca, "trace.json")); !os.IsNotExist(err) {
		t.Fatal("correction kept obsolete case")
	}
	if _, err := os.Stat(v.CasePath); err != nil {
		t.Fatal("changed legacy case", err)
	}
}

func TestLibraryKeepsDescendantAndRejectsCollisions(t *testing.T) {
	a, ca, b, cb := libraryPaths(t)
	base, oldCases := filepath.Dir(filepath.Dir(a)), filepath.Dir(filepath.Dir(ca))
	saveVersion(t, base, oldCases, initial(), 1)
	if err := os.MkdirAll(filepath.Dir(a), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(a, "trace"), os.DirFS(filepath.Join(base, "trace"))); err != nil {
		t.Fatal(err)
	}
	if err := replaceLocal(filepath.Join(ca, "trace.json"), readVersion(t, filepath.Join(oldCases, "trace.json"))); err != nil {
		t.Fatal(err)
	}
	v := saveVersion(t, a, ca, patchProposal(t, a, Context, true, correction), 2)
	got, err := ManageLibrary(a, ca, "import", "trace", true)
	if err != nil || !strings.Contains(got, "kept workspace v2") || !strings.Contains(readVersion(t, v.SkillPath), correction.Text) {
		t.Fatal(got, err)
	}
	saveVersion(t, b, cb, initial(), 1)
	if _, err = ManageLibrary(a, ca, "share", "trace", true); err != nil {
		t.Fatal(err)
	}
	if _, err = ManageLibrary(b, cb, "share", "trace", true); err == nil {
		t.Fatal("replaced a shared skill")
	}
	if _, err = ManageLibrary(b, cb, "unshare", "trace", true); err == nil {
		t.Fatal("replaced a private skill")
	}
	if _, err = ManageLibrary(a, ca, "share", "../trace", true); err == nil {
		t.Fatal("accepted a path")
	}
}

func TestLibraryConcurrentShare(t *testing.T) {
	a, ca, b, cb := libraryPaths(t)
	saveVersion(t, a, ca, initial(), 1)
	saveVersion(t, b, cb, initial(), 1)
	results := make(chan error, 2)
	for _, pair := range [][2]string{{a, ca}, {b, cb}} {
		go func() { _, err := ManageLibrary(pair[0], pair[1], "share", "trace", true); results <- err }()
	}
	if (<-results == nil) == (<-results == nil) {
		t.Fatal("expected exactly one successful move")
	}
	for _, root := range []string{a, b} {
		caseDir := ca
		if root == b {
			caseDir = cb
		}
		if _, err := History(root, caseDir, "trace", 1); err != nil {
			t.Fatal(err)
		}
	}
}
