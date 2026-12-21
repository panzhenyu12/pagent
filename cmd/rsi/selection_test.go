package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

func TestReadjudicateStatusAndRefresh(t *testing.T) {
	dir := t.TempDir()
	a, b, log := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "history.jsonl")
	rows := []rsi.TrialResult{{SchemaVersion: 1, TaskID: "x", Answer: "private", HarnessFingerprint: "h", PolicyModel: "model", PolicyProvider: "test", Usage: provider.NormalizedUsage{Output: 5}, WeightedUnits: 20, Validity: rsi.ValidityOK}}
	save := func(path string) {
		if err := rsi.WriteTrialsJSONL(path, rows); err != nil {
			t.Fatal(err)
		}
	}
	save(a)
	save(b)
	var out bytes.Buffer
	run := func(args ...string) error { out.Reset(); return runCLI(context.Background(), args, &out, &out) }
	score := func(id string) error {
		return run("readjudicate", "-incumbent", a, "-candidate", b, "-history", log, "-record", id, "-predict", "x")
	}
	for _, id := range []string{"one", "two", "three"} {
		if err := score(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := run("status", "-history", log); err != nil {
		t.Fatal(err)
	}
	var state rsi.Schedule
	if err := json.Unmarshal(out.Bytes(), &state); err != nil || !state.Refresh || !state.Stalled {
		t.Fatal(state, err)
	}
	if err := score("four"); err == nil || !strings.Contains(err.Error(), "refresh") {
		t.Fatal(err)
	}
	rows[0].TracePath = "fresh"
	save(a)
	if err := score("four"); err != nil {
		t.Fatal(err)
	}
	if score("four") == nil {
		t.Fatal("duplicate edit")
	}
	if err := run("readjudicate", "-incumbent", a, "-candidate", b, "-history", log, "-record", "over", "-rounds", "4"); err == nil || !strings.Contains(err.Error(), "round limit") {
		t.Fatal(err)
	}
	rows[0].TaskID = "other"
	save(a)
	save(b)
	if score("other") == nil {
		t.Fatal("incompatible suite")
	}
	if run("readjudicate", "-incumbent", a, "-candidate", b, "-diagnostic", "-history", log, "-record", "audit") != nil || !strings.Contains(out.String(), "diagnostic_only") {
		t.Fatal(out.String())
	}
	rows[0].TaskID = "x"
	save(a)
	save(b)
	if run("readjudicate", "-incumbent", a, "-candidate", b, "-history", log) != nil {
		t.Fatal("diagnostic entries should not constrain selection")
	}
	raw, err := os.ReadFile(log)
	if err != nil || bytes.Contains(raw, []byte("private")) {
		t.Fatal("sensitive output", err)
	}
	for _, bad := range [][]string{{"status", "-rounds", "abc"}, {"status", "-rounds", "0"}, {"status", "-history", "missing"}, {"readjudicate"}, {"readjudicate", "-incumbent", "missing", "-candidate", b}, {"readjudicate", "-incumbent", a, "-candidate", "missing"}, {"readjudicate", "-incumbent", a, "-candidate", b, "-base", "missing", "-head", "also-missing"}, {"reevaluate", "-tasks", "../../eval/trace-cases"}} {
		if run(bad...) == nil {
			t.Fatal(bad)
		}
	}
}

func TestReadjudicateBindsEvidenceToCommits(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	if err := os.Mkdir(filepath.Join(dir, "harness"), 0755); err != nil {
		t.Fatal(err)
	}
	commit := func(prompt string) string {
		if err := os.WriteFile(filepath.Join(dir, "harness/system_prompt.md"), []byte(prompt), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", "harness")
		git("-c", "user.name=Offline", "-c", "user.email=offline@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
		return git("rev-parse", "HEAD")
	}
	base, head := commit("old"), commit("new")
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	save := func(file, rev, model string) {
		row := rsi.TrialResult{SchemaVersion: 1, TaskID: "task", HarnessCommit: rev, HarnessFingerprint: "fp", PolicyModel: model, PolicyProvider: "stub", Usage: provider.NormalizedUsage{Output: 1}, WeightedUnits: 4, Validity: rsi.ValidityOK}
		if err := rsi.WriteTrialsJSONL(file, []rsi.TrialResult{row}); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	run := func() error {
		out.Reset()
		return runSelection("readjudicate", []string{"-incumbent", a, "-candidate", b, "-base", base, "-head", head, "-root", dir}, &out)
	}
	save(a, base, "model")
	save(b, base, "model")
	if err := run(); err == nil || !strings.Contains(err.Error(), "commit") {
		t.Fatal(err)
	}
	save(b, head, "different")
	if err := run(); err == nil || !strings.Contains(err.Error(), "policy") {
		t.Fatal(err)
	}
	save(b, head, "model")
	if err := run(); err != nil || !strings.Contains(out.String(), "\"prompt\"") {
		t.Fatal(err, out.String())
	}
}
