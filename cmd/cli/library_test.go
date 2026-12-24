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
