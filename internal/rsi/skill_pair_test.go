package rsi

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type pairStub struct{ prompts *[]string }

func (*pairStub) Name() string  { return "stub" }
func (*pairStub) Model() string { return "arbitrary" }
func (s *pairStub) Complete(_ context.Context, q provider.TurnRequest) (provider.TurnResponse, error) {
	*s.prompts = append(*s.prompts, q.SystemPrompt)
	return provider.TurnResponse{Text: "ok", StopReason: provider.StopEndTurn, Usage: provider.NormalizedUsage{Output: 3, UncachedInput: 20}}, nil
}

func TestSkillPair(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	write := func(body string) string {
		file := filepath.Join(t.TempDir(), "audit-events", "SKILL.md")
		if err := os.Mkdir(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	p := SkillPair{Control: write(sampleSkill)}
	for _, invalid := range []string{sampleSkill, strings.Replace(sampleSkill, "track changes", "other scope", 1) + "more", "no metadata"} {
		p.Candidate = write(invalid)
		if _, err = p.arms(h); err == nil {
			t.Fatal("accepted non-body change")
		}
	}
	p.Candidate = write(strings.Replace(sampleSkill, "Select records in order.", "Check all keys.", 1))
	arms, err := p.arms(h)
	if err != nil {
		t.Fatal(err)
	}
	base := h.SystemPrompt + "\n\n# Skill: audit-events\n\n"
	a, b := base+strings.TrimSpace(sampleSkill), base+strings.TrimSpace(strings.Replace(sampleSkill, "Select records in order.", "Check all keys.", 1))
	if arms[0].Fingerprint == arms[1].Fingerprint || strings.Contains(h.SystemPrompt, "audit-events") {
		t.Fatal("invalid harness copy")
	}
	var prompts []string
	proto := protocol{run: RunConfig{MaxOutputTokens: 512, PolicyModel: "arbitrary", PolicyProvider: "stub", ThinkingLevel: provider.ThinkingLow,
		ProviderFactory: func(context.Context) (provider.Provider, error) { return &pairStub{&prompts}, nil }}}
	tasks := []TaskSpec{{ID: "fixture", Prompt: "read the records", ReadOnly: true, Diagnostic: true, Grader: GraderSpec{AnswerRegex: []string{"ok"}}}}
	out := t.TempDir()
	run := func() (*PairResult, error) {
		return runPairBatches(context.Background(), proto, arms, tasks, 1, 10000, "abcdef1234", out, io.Discard)
	}
	for range 2 {
		got, err := run()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(prompts, []string{a, b, b, a}) || got.Decision.Accepted || !got.Decision.Diagnostic || got.Decision.Comparison.ValidPairs != 2 || got.Total.Tokens != 92 {
			t.Fatal("order, replay, or accounting", got, prompts)
		}
	}
	path := filepath.Join(out, "b01-control", "traces", "fixture_t0.jsonl")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range [][]byte{bytes.ReplaceAll(src, []byte(arms[0].SystemSHA256), []byte(arms[1].SystemSHA256)), bytes.ReplaceAll(src, []byte("tools_sha256"), []byte("removed"))} {
		if err = os.WriteFile(path, changed, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = run(); err == nil || len(prompts) != 4 {
			t.Fatal("accepted or rebilled a mismatched trace")
		}
	}
}

func TestPairTasks(t *testing.T) {
	t.Chdir("../..")
	o, err := LoadOptions("rsi.json")
	if err != nil {
		t.Fatal(err)
	}
	tasks, sets, err := pairTasks(o, []string{"skill-transfer", "skill-stress", "skill-fresh"})
	if err != nil || len(tasks) != 10 || len(sets) != 3 {
		t.Fatal(sets, err)
	}
	for _, names := range [][]string{{o.Split}, {o.HeldoutSplit}, {"skill-fresh", "skill-fresh"}} {
		if _, _, err = pairTasks(o, names); err == nil {
			t.Fatal("accepted reserved or duplicate suite", names)
		}
	}
}
