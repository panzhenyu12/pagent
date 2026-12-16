package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSkillTool_ReadsOnlyRegisteredSkill(t *testing.T) {
	dir := t.TempDir()
	skillPath := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("---\nname: demo-sop\ndescription: Demo.\n---\nStep 1: check logs.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	skills := map[string]string{"demo-sop": skillPath}
	def := NewReadSkillTool(
		func(name string) (string, bool) {
			p, ok := skills[name]
			return p, ok
		},
		func() []string { return []string{"demo-sop"} },
	)

	if def.EffectiveRisk() != RiskReadOnly {
		t.Fatalf("read_skill must be RiskReadOnly, got %v", def.EffectiveRisk())
	}

	out, err := def.Handler(context.Background(), json.RawMessage(`{"name":"demo-sop"}`))
	if err != nil {
		t.Fatalf("read_skill failed: %v", err)
	}
	if !strings.Contains(out, "Step 1: check logs.") {
		t.Fatalf("unexpected output: %s", out)
	}

	// Path traversal or unregistered skill must fail cleanly
	if _, err := def.Handler(context.Background(), json.RawMessage(`{"name":"../../etc/passwd"}`)); err == nil {
		t.Fatal("expected error for unregistered/traversal skill name")
	}
}
