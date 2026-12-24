package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestPersonalScope(t *testing.T) {
	root, cases, a, b := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	one, c1, err := scopedLibrary(root, cases, a, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	two, c2, err := scopedLibrary(root, cases, b, "workspace")
	if err != nil || one == two || c1 == c2 || one == c1 {
		t.Fatal(err, one, two, c1, c2)
	}
	alias := filepath.Join(b, "alias")
	if err := os.Symlink(a, alias); err != nil {
		t.Fatal(err)
	}
	if got, c, err := scopedLibrary(root, cases, alias, "workspace"); err != nil || got != one || c != c1 {
		t.Fatal(got, c, err)
	}
	if got, c, err := scopedLibrary(root, cases, b, "global"); err != nil || got != root || c != cases {
		t.Fatal(got, c, err)
	}
	if _, _, err := scopedLibrary(root, cases, b, "other"); err == nil {
		t.Fatal("unknown scope")
	}
	d := filepath.Join(one, "demo")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte("---\nname: demo\ndescription: Demo.\n---\nAn example.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{one, two, root} {
		skills, err := discoverAllSkills(a, "", dir)
		if err != nil || (len(skills) == 1) != (dir == one) || strings.Contains(skill.FormatPromptSection(skills), root) {
			t.Fatal(skills, err)
		}
	}
}
