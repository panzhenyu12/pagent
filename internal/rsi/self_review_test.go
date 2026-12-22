package rsi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type checkStub struct{ calls int }

func (*checkStub) Name() string  { return "stub" }
func (*checkStub) Model() string { return "offline" }
func (s *checkStub) Complete(_ context.Context, q provider.TurnRequest) (provider.TurnResponse, error) {
	s.calls++
	r := provider.TurnResponse{Text: "wrong", StopReason: provider.StopEndTurn, Usage: provider.NormalizedUsage{UncachedInput: 8, Output: 2}}
	switch len(q.Messages) {
	case 1:
		r.Text = ""
		r.StopReason = provider.StopToolUse
		r.ToolCalls = []provider.ToolCall{{Name: "read_file", ID: "c", Arguments: json.RawMessage(`{"path":"input.txt"}`)}, {Name: "read_file", ID: "d", Arguments: json.RawMessage(`{"path":"missing.txt"}`)}}
	case 3:
		if len(q.Messages[2].ToolResults) != 2 || !q.Messages[2].ToolResults[1].IsError || strings.Contains(q.Messages[2].ToolResults[1].Content, "pagent-rsi-work") {
			return r, fmt.Errorf("missing read")
		}
	case 5:
		if q.Messages[3].Content != "wrong" {
			return r, fmt.Errorf("different draft")
		}
		if strings.HasSuffix(q.Messages[4].Content, "Trace the active branch.") {
			r.Text = "correct"
		}
	default:
		return r, fmt.Errorf("unexpected model call")
	}
	return r, nil
}
func TestOneRuleSharedDraft(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	fixture := t.TempDir()
	if err = os.WriteFile(filepath.Join(fixture, "input.txt"), []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := HashDir(fixture)
	if err != nil {
		t.Fatal(err)
	}
	s := &checkStub{}
	p := protocol{run: RunConfig{Harness: h, HarnessCommit: "abcdef1234", PolicyProvider: s.Name(), PolicyModel: s.Model(), MaxOutputTokens: 512,
		ThinkingLevel: provider.ThinkingLow, TrialsPerTask: 1, Concurrency: 1,
		Tasks:           []TaskSpec{{ID: "test", FixtureDir: fixture, FixtureHash: digest, ReadOnly: true, Diagnostic: true, Prompt: "Which branch?", Grader: GraderSpec{AnswerRegex: []string{"^correct$"}}}},
		ProviderFactory: func(context.Context) (provider.Provider, error) { return s, nil }}}
	dir := t.TempDir()
	rules := []reviewRule{{"generic", ""}, {"path", "Trace the active branch."}}
	run := func() (*SelfReviewResult, error) {
		return reviewBatches(context.Background(), p, rules, 2, 10000, dir, io.Discard)
	}
	for range 2 {
		r, err := run()
		if err != nil {
			a, _ := ReadTrialsJSONL(filepath.Join(dir, "b01-p01", "trials.jsonl"))
			t.Fatal(err, a)
		}
		if s.calls != 8 || r.Total.Tokens != 80 || r.Draft.Tokens != 40 || r.FromDraft["generic"].Fixed != 0 || r.FromGeneric["path"].Fixed != 2 || r.FromDraft["path"].TokensAfter != 60 {
			t.Fatal("billing or matching error", r, s.calls)
		}
	}
	f := filepath.Join(dir, "b01-p02/traces/test_t0.jsonl")
	raw, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(f, bytes.ReplaceAll(raw, []byte("Trace the active branch."), []byte("different")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = run(); err == nil || s.calls != 8 {
		t.Fatal("accepted or rebilled mismatched review")
	}
}

func TestReviewRules(t *testing.T) {
	for _, s := range []string{`[]`, `[{"name":"a","rule":"tip"},{"name":"b"}]`, `[{"name":"a"},{"name":"a","rule":"tip"}]`, `[{"name":"a"},{"name":"b","rule":"tip","model":"unwanted"}]`, `[{"name":"a"},{"name":"b","rule":"x\ny"}]`} {
		if _, err := reviewRules([]byte(s)); err == nil {
			t.Fatal("accepted", s)
		}
	}
}
