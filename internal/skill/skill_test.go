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
