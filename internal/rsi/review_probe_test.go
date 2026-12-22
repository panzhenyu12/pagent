package rsi

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestScriptedReviewsAndBilling(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "data.csv"), []byte("a\nb\n"), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := HashDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	stub := &pairStub{&prompts}
	cfg := RunConfig{Harness: h, HarnessCommit: "abcdef1234", PolicyProvider: stub.Name(), PolicyModel: stub.Model(),
		MaxOutputTokens: 512, ThinkingLevel: provider.ThinkingLow, TrialsPerTask: 1, Concurrency: 1,
		ProviderFactory: func(context.Context) (provider.Provider, error) { return stub, nil }}
	for _, name := range []string{"partial", "whole"} {
		cfg.Tasks = append(cfg.Tasks, TaskSpec{ID: name, Prompt: "Verify all data.csv entries", FixtureDir: root, FixtureHash: hash, ReadOnly: true, Diagnostic: true, Grader: GraderSpec{AnswerRegex: []string{"^ok$"}}})
	}
	raw := `{"partial":{"calls":[["read_file",{"path":"data.csv","end_line":1}]],"draft":"wrong"},
		"whole":{"calls":[["read_file",{"path":"data.csv"}]],"draft":"wrong"}}`
	ctx := context.Background()
	for _, invalid := range []string{"{}", strings.ReplaceAll(raw, "read_file", "exec"), strings.ReplaceAll(raw, "data.csv", "missing.csv")} {
		if _, err := scriptedDrafts(ctx, cfg, t.TempDir(), []byte(invalid)); err == nil {
			t.Fatal("invalid probe accepted")
		}
	}
	out := t.TempDir()
	for range 2 {
		seeds, err := scriptedDrafts(ctx, cfg, t.TempDir(), []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		rules := []reviewRule{{Name: "check", Rule: "Check the evidence.", OnDemand: true}}
		res, err := reviewBatches(ctx, protocol{run: cfg}, rules, 1, 10000, out, seeds, true, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		r := res.Routed
		if len(prompts) != 2 || !res.Scripted || res.Draft.Tokens != 0 || res.Total.Tokens != 46 ||
			r.FromDraft.TokensAfter != 23 || r.Triggered.Pairs != 1 || r.Triggered.Fixed != 1 ||
			r.Skipped.Fixed != 1 || r.FromFixed.Hurt != 1 || r.FromDraft.Fixed != 1 {
			t.Fatal("wrong trigger or duplicated charge", r, len(prompts))
		}
	}
}
