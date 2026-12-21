package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/rsi"
)

func TestEvolutionCommandBoundary(t *testing.T) {
	t.Chdir(t.TempDir())
	var out, log bytes.Buffer
	run := func(args ...string) error { return runCLI(context.Background(), args, &out, &log) }
	for _, bad := range [][]string{{"run"}, {"run", "-domain", "x", "positional"}, {"heldout", "-domain", "../x"}, {"heldout", "-domain", "demo", "-round", "0"}} {
		if run(bad...) == nil {
			t.Fatal(bad)
		}
	}
	dir := "runs/demo/r01"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte(`{"outcome":"promoted","decision":{"critical_regressions":["private"]},"audit":{"pairs":15,"before":0.6,"after":0.8,"pass":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("heldout", "-domain", "demo"); err != nil || !strings.Contains(out.String(), `"pairs": 15`) || strings.Contains(out.String(), "private") {
		t.Fatal(err, out.String())
	}
}

func TestSkillPairProfileAndResume(t *testing.T) {
	t.Chdir("../..")
	t.Setenv("ANTHROPIC_API_KEY", "offline")
	t.Setenv("ANTHROPIC_MODEL", "alternate-policy")
	opt, err := rsi.LoadOptions("rsi.json")
	if err != nil {
		t.Fatal(err)
	}
	opt.Policy, opt.Thinking, opt.Mentor = "claude", "off", "unused"
	opt.Features, opt.Experience = "absent-features", "absent-notes"
	// No request can start, even if the STOP check is removed.
	opt.Limit = int(opt.TaskBudget)
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.json")
	raw, err := json.Marshal(opt)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(profile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "STOP"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		var out, log bytes.Buffer
		return runCLI(context.Background(), []string{"skill-pair", "-config", profile,
			"-control", "eval/skill-seeds/record-reconciliation/SKILL.md",
			"-candidate", "eval/experiments/m3b-first/r06/record-reconciliation/SKILL.md",
			"-splits", "skill-fresh", "-out", dir}, &out, &log)
	}
	if err = run(); err == nil || !strings.Contains(err.Error(), "STOP") {
		t.Fatal("expected preflight only", err)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var plan struct{ Policy, Thinking string }
	if json.Unmarshal(manifest, &plan) != nil || plan.Policy != "anthropic:alternate-policy" || plan.Thinking != "off" {
		t.Fatal(plan)
	}
	t.Setenv("ANTHROPIC_MODEL", "another-policy")
	if err = run(); err == nil || !strings.Contains(err.Error(), "changed pair manifest") {
		t.Fatal("accepted mixed policies", err)
	}
}
