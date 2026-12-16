package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverAndFormatPromptSection(t *testing.T) {
	root := t.TempDir()

	writeSkill := func(dir, content string) {
		p := filepath.Join(root, "skills", dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 故意乱序创建，验证 Discover 按 Name 稳定排序
	writeSkill("zeta", "---\nname: zeta-check\ndescription: \"Check zeta rules.\"\n---\n# Zeta\nBody.")
	writeSkill("alpha", "---\nname: alpha-audit\ndescription: Audit alpha docs.\n---\n# Alpha\nBody.")
	// 缺少 description 的无效技能应自动跳过
	writeSkill("broken", "---\nname: broken\n---\nNo description.")

	skills, err := Discover(root, "skills")
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(skills) != 2 {
		t.Fatalf("expected 2 valid skills, got %d: %+v", len(skills), skills)
	}
	if skills[0].Name != "alpha-audit" || skills[1].Name != "zeta-check" {
		t.Fatalf("expected sorted skills [alpha-audit, zeta-check], got %+v", skills)
	}
	if skills[0].RelPath != "skills/alpha/SKILL.md" {
		t.Fatalf("unexpected RelPath: %q", skills[0].RelPath)
	}

	section := FormatPromptSection(skills)
	if !strings.Contains(section, "- alpha-audit (skills/alpha/SKILL.md): Audit alpha docs.") {
		t.Fatalf("unexpected prompt section:\n%s", section)
	}
	if !strings.Contains(section, "read_file") {
		t.Fatalf("prompt section should instruct model to use read_file")
	}
}

func TestDiscover_MissingDirIsNonFatal(t *testing.T) {
	skills, err := Discover(t.TempDir(), "nonexistent")
	if err != nil {
		t.Fatalf("expected nil error for missing skills dir, got %v", err)
	}
	if len(skills) != 0 {
		t.Fatalf("expected 0 skills, got %d", len(skills))
	}
	if got := FormatPromptSection(skills); got != "" {
		t.Fatalf("expected empty prompt section, got %q", got)
	}
}

func TestDiscover_MultilineFrontmatterTopicAndArchiveSkipped(t *testing.T) {
	root := t.TempDir()
	mk := func(rel, body string) {
		p := filepath.Join(root, "skills", rel)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "SKILL.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mk("ops-debug", "---\nname: ops-debug\ntopic: debugging\ndescription: >-\n  Use when diagnosing online\n  production alerts.\n---\n# Ops\nBody.\n")
	mk("_archive/old-skill", "---\nname: old-skill\ndescription: Archived.\n---\nOld.\n")
	mk("_archive", "---\nname: archive-root\ndescription: Should be skipped.\n---\nOld.\n")

	skills, err := Discover(root, "skills")
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("expected 1 active skill, got %d: %+v", len(skills), skills)
	}
	if skills[0].Name != "ops-debug" || skills[0].Topic != "debugging" {
		t.Fatalf("unexpected skill metadata: %+v", skills[0])
	}
	if skills[0].Description != "Use when diagnosing online production alerts." {
		t.Fatalf("unexpected folded description: %q", skills[0].Description)
	}

	cat := NewCatalog(skills)
	if got, ok := cat.Get("ops-debug"); !ok || got.Topic != "debugging" {
		t.Fatalf("Catalog.Get failed: %+v ok=%v", got, ok)
	}
	cat.Replace([]Skill{
		{Name: "b-skill", Description: "B"},
		{Name: "a-skill", Description: "A"},
	})
	names := cat.Names()
	if len(names) != 2 || names[0] != "a-skill" || names[1] != "b-skill" {
		t.Fatalf("expected sorted names after Replace, got %v", names)
	}
}
