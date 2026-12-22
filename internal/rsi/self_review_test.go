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

type checkStub struct {
	calls int
	list  bool
	omit  bool
}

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
		if s.list {
			r.Text = "one,two,three"
		}
		if len(q.Messages[2].ToolResults) != 2 || !q.Messages[2].ToolResults[1].IsError || strings.Contains(q.Messages[2].ToolResults[1].Content, "pagent-rsi-work") {
			return r, fmt.Errorf("missing read")
		}
	case 5:
		if s.list {
			want := "one,two,three"
			if s.omit {
				want = "one,three"
			}
			if q.Messages[3].Content != want || q.Messages[3].ProviderMeta != nil {
				return r, fmt.Errorf("omission leaked")
			}
			r.Text = "one,two,three"
			break
		}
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
	rules := []reviewRule{{Name: "generic"}, {Name: "path", Rule: "Trace the active branch.", OnDemand: true}}
	run := func() (*SelfReviewResult, error) {
		return reviewBatches(context.Background(), p, rules, 2, 10000, dir, nil, false, io.Discard)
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
	p.auditOnly = true
	if _, err := run(); err != nil || s.calls != 8 {
		t.Fatal("failed offline replay", err)
	}
	absent := t.TempDir()
	if _, err := reviewBatches(context.Background(), p, rules, 1, 10000, absent, nil, false, io.Discard); err == nil || s.calls != 8 {
		t.Fatal("audit requested missing trial")
	}
	if files, err := os.ReadDir(absent); err != nil || len(files) > 0 {
		t.Fatal("audit wrote output", err)
	}
	p.auditOnly = false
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

	if _, err = omissionDrafts(context.Background(), filepath.Join(dir, "b01-p00"), p); err == nil {
		t.Fatal("accepted incorrect omission source")
	}
	s.list = true
	p.run.Tasks[0].Grader.AnswerRegex = []string{"^one,two,three$"}
	// Generate the source through the same review controller. This includes
	// its canonical missing-file errors, unlike an ordinary evaluation.
	source := t.TempDir()
	if _, err = reviewBatches(context.Background(), p, rules, 1, 10000, source, nil, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	p.run.OutDir = filepath.Join(source, "b01-p00")
	path := filepath.Join(p.run.OutDir, "trials.jsonl")
	sample, err := ReadTrialsJSONL(path)
	if err != nil || len(sample) != 1 || !sample[0].Grade.Passed {
		t.Fatal(err, sample)
	}
	seeds, err := omissionDrafts(context.Background(), p.run.OutDir, p)
	if err != nil {
		t.Fatal(err)
	}
	s.omit = true
	dir = t.TempDir()
	for range 2 {
		r, err := reviewBatches(context.Background(), p, rules, 1, 10000, dir, seeds, false, io.Discard)
		if err != nil || !r.Omission || r.Total.Tokens != 20 || r.FromDraft["generic"].Fixed != 1 || s.calls != 14 {
			t.Fatal("incorrect omission billing or grade", r, err, s.calls)
		}
	}
	if original, err := ReadTrialsJSONL(path); err != nil || original[0].Answer != sample[0].Answer || !original[0].Grade.Passed {
		t.Fatal("source was changed", err)
	}
}

func TestControlledOmission(t *testing.T) {
	if omitMiddle("a,b,c,d") != "a,b,d" || omitMiddle("x,y") != "x" {
		t.Fatal("wrong omitted index")
	}
	for _, v := range []string{"x", "", "a,,b", "a,b\nc"} {
		if omitMiddle(v) != "" {
			t.Fatal("accepted malformed list", v)
		}
	}
}

func TestReviewRules(t *testing.T) {
	const inputs = `[{"name":"generic"},{"name":"a","rule":"Trace the key."},{"name":"b","rule":"Check its version."},`
	rules, err := reviewRules([]byte(inputs + `{"name":"both","combine":["a","b"]}]`))
	if err != nil || len(rules) != 4 || rules[3].Rule != "Trace the key. Check its version." {
		t.Fatal(rules, err)
	}
	for _, tail := range []string{
		`{"name":"x","combine":["a"]}`, `{"name":"x","combine":["generic","a"]}`,
		`{"name":"x","combine":["b","absent"]}`, `{"name":"x","combine":["a","a"]}`,
		`{"name":"x","combine":["a","b"],"rule":"override"}`,
		`{"name":"x","combine":["a","b"]},{"name":"y","combine":["b","a"]}`,
		`{"name":"x","combine":["a","b"]},{"name":"y","combine":["b","x"]}`,
	} {
		if _, err := reviewRules([]byte(inputs + tail + "]")); err == nil {
			t.Fatal("accepted", tail)
		}
	}
	for _, s := range []string{`[]`, `[{"name":"a","rule":"tip"},{"name":"b"}]`, `[{"name":"a"},{"name":"a","rule":"tip"}]`, `[{"name":"a"},{"name":"b","rule":"tip","model":"unwanted"}]`, `[{"name":"a"},{"name":"b","rule":"x\ny"}]`} {
		if _, err := reviewRules([]byte(s)); err == nil {
			t.Fatal("accepted", s)
		}
	}
}

func TestRGReplayRequiresIdenticalLines(t *testing.T) {
	want := "a:1:X\nb:1:Y\nb:2:Y\n"
	p := draftReplay{expected: []provider.ToolResult{{ToolName: "rg_search", Content: want}}}
	if p.searchOrder("b:1:Y\nb:2:Y\na:1:X\n") != want {
		t.Fatal("did not restore order")
	}
	for _, different := range []string{"a:1:X\nb:1:Y\nb:1:Y\n", "a:1:X\nb:2:Y\n", "a:1:X\nb:1:Y\nb:2:Z\n"} {
		if p.searchOrder(different) != different {
			t.Fatal("changed evidence")
		}
	}
}
