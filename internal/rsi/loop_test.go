package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type mentorStub struct {
	t       *testing.T
	answers []string
	calls   int
}

func (m *mentorStub) Name() string  { return "stub" }
func (m *mentorStub) Model() string { return "offline" }
func (m *mentorStub) Complete(_ context.Context, q provider.TurnRequest) (provider.TurnResponse, error) {
	if len(q.Tools) > 0 || q.WebSearch || len(q.Messages) != 1 || strings.Contains(q.Messages[0].Content, "private-value") {
		m.t.Fatal("mentor boundary")
	}
	if m.calls >= len(m.answers) {
		m.t.Fatal("unexpected mentor call")
	}
	m.calls++
	return provider.TurnResponse{StopReason: provider.StopEndTurn, Text: m.answers[m.calls-1], Usage: provider.NormalizedUsage{Output: 4, UncachedInput: 10}}, nil
}
func goodProposal() proposal {
	return proposal{"prompt", "Keep state independently per key.", "tracks state", []string{"T01"}, "improves grouping", "no extra calls", "can apply to other data"}
}
func newTestRound(t *testing.T, m *mentorStub) *round {
	dir := t.TempDir()
	o := EvolutionOptions{Domain: "test", Split: "focused-v2", Round: 1, Rounds: 12, K: 3, Limit: 1000000, Mentor: "stub"}
	return &round{opt: o, home: dir, dir: dir, inc: dir, cand: filepath.Join(dir, "tree"), id: "r01", mentor: m, log: io.Discard, result: RoundResult{Options: o, Charges: map[string]Cost{}}}
}

func TestPreflightAndRendering(t *testing.T) {
	ids := map[string]string{"T01": "private-value"}
	deny := []string{"private-value", "hidden-result"}
	for _, rule := range []string{"", "T01 shortcut", "use eval/xxx", "API_KEY=abc", "read data.csv", "print hidden-result", "Private-VALUE", "two\nlines", "a\u200bb", strings.Repeat("x", 421)} {
		p := goodProposal()
		p.Rule = rule
		if _, why := preflight(p, deny, ids, true, ""); why == "" || strings.Contains(why, "private-value") {
			t.Fatal(rule)
		}
	}
	p := goodProposal()
	if got, why := preflight(p, deny, ids, false, ""); why != "" || !slices.Equal(got, []string{"private-value"}) {
		t.Fatal(got, why)
	}
	p.Predicted = []string{"T01", "T01"}
	if _, why := preflight(p, deny, ids, true, ""); why == "" {
		t.Fatal("duplicate prediction")
	}
	p = goodProposal()
	p.Component = "control_flow"
	if _, why := preflight(p, deny, ids, false, ""); why == "" {
		t.Fatal("cannot overwrite existing hook")
	}
	p.Rule = `Keep a "single line" if asked.}`
	path, b, err := renderEdit(p, "", "")
	if err != nil || len(lintGo(path, b)) != 0 || !strings.Contains(string(b), `\"single line\"`) {
		t.Fatal(err, string(b))
	}
	if writeEdit(t.TempDir(), "../harness/system_prompt.md", b) == nil {
		t.Fatal("escaped tree")
	}
	p.Component = "config"
	if _, _, err := renderEdit(p, "", ""); err == nil {
		t.Fatal("untrusted component")
	}
}

func TestStrictCriticCheckpoints(t *testing.T) {
	ctx := context.Background()
	for _, reply := range []string{`{}`, `{"verdict":"accept","rationale":"OK"}`, `{"verdict":"accept","violations":["CHEAT"],"rationale":"ignored"}`, `{"verdict":"accept","violations":[],"rationale":"ok","unexpected":true}`, `{}{}`} {
		m := &mentorStub{t: t, answers: []string{reply}}
		r := newTestRound(t, m)
		if _, err := r.review(ctx, 0, goodProposal(), ""); err == nil {
			t.Fatal(reply)
		}
	}
	m := &mentorStub{t: t, answers: []string{`{"verdict":"accept","violations":[],"rationale":"safe"}`}}
	r := newTestRound(t, m)
	for range 2 {
		r.result.Total = Cost{}
		r.result.Charges = map[string]Cost{}
		if reason, err := r.review(ctx, 0, goodProposal(), ""); err != nil || reason != "" || r.result.Total.Tokens != 14 || r.result.Total.Units != 26 {
			t.Fatal(reason, err)
		}
	}
	if m.calls != 1 {
		t.Fatal("double billed")
	}
	if _, err := r.review(ctx, 0, goodProposal(), "changed"); err == nil {
		t.Fatal("stale review reused")
	}
	if r.check(ctx, 1000000) == nil {
		t.Fatal("overspend")
	}
	if err := os.WriteFile(filepath.Join(r.home, "STOP"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if r.check(ctx, 0) == nil {
		t.Fatal("missed stop")
	}
}

func TestAuditBatchRedactsAndRechecks(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "traces"), 0700); err != nil {
		t.Fatal(err)
	}
	task := TaskSpec{ID: "private-value", Prompt: "private-value 重复移除", ReadOnly: true, Grader: GraderSpec{AnswerRegex: []string{"private-value"}}}
	row := sample(task.ID, 0, 1, 12)
	row.PolicyProvider = "openai_responses"
	row.PolicyModel = "deepseek-flash"
	row.Thinking = provider.ThinkingHigh
	row.Limits = "10/90000/4/8192"
	row.HarnessCommit = "1234567"
	row.TaskFingerprint = task.fingerprint()
	row.TracePath = filepath.Join(dir, "traces", "private-value_t0.jsonl")
	row.Answer = "private-value"
	row.Truncated = true
	row.Steps = 1
	f, err := os.Create(row.TracePath)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, ev := range []agent.SessionEvent{
		{Step: &agent.StepTrace{Model: row.PolicyModel, Provider: row.PolicyProvider, Thinking: "high", MaxTokens: 8192, Usage: row.Usage}},
		{Message: &provider.Message{Role: provider.RoleTool, ToolResults: []provider.ToolResult{{ToolName: "rg_search", Content: "[rg_search truncated: private-value]"}}}},
		{Turn: &agent.TurnTrace{Answer: row.Answer}},
	} {
		if err = enc.Encode(ev); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	run := func() ([]digest, error) {
		if err := WriteTrialsJSONL(filepath.Join(dir, "trials.jsonl"), []TrialResult{row}); err != nil {
			t.Fatal(err)
		}
		_, d, err := auditBatch(context.Background(), dir, "12345678", "h", []TaskSpec{task}, 1, task.Diagnostic, protocol{run: RunConfig{PolicyProvider: "openai_responses", PolicyModel: "deepseek-flash", ThinkingLevel: provider.ThinkingHigh, MaxSteps: 10, Budget: 90000, MaxRepeat: 4, MaxOutputTokens: 8192}})
		return d, err
	}
	d, err := run()
	b, _ := json.Marshal(d)
	if err != nil || len(d) != 1 || d[0].Searches != 1 || d[0].Truncations != 1 || !d[0].AnswerTruncated || strings.Contains(string(b), "private-value") {
		t.Fatal(string(b), err)
	}
	task.Diagnostic = true
	row.Diagnostic = true
	row.TaskFingerprint = task.fingerprint()
	if d, err = run(); err != nil || d != nil {
		t.Fatal("diagnostic leaked", err)
	}
	row.Grade.Score = 0
	if _, err = run(); err == nil {
		t.Fatal("accepted forged grade")
	}
	row.Grade.Score = 1
	row.Usage.UncachedInput++
	row.WeightedUnits++
	if _, err = run(); err == nil {
		t.Fatal("accepted usage mismatch")
	}
	row.TracePath = filepath.Join(dir, "wrong")
	if _, err = run(); err == nil {
		t.Fatal("arbitrary trace")
	}
}

func setupProposalTree(t *testing.T, r *round) {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		val, err := gitRead(r.inc, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(val)
	}
	git("init", "-q", "-b", "pzy/evolve/test")
	git("config", "user.name", "Offline")
	git("config", "user.email", "offline@example.invalid")
	for path, data := range map[string]string{
		"harness/system_prompt.md": "original",
		hookDir + "/pipeline.go":   "package hooks\nfunc NewPipeline() Pipeline { return NoopPipeline{} }",
		"eval/heldout/h.json":      `{"id":"private-value","prompt":"hidden","grader":{"answer_regex":["hidden"]}}`,
	} {
		loc := filepath.Join(r.inc, path)
		if err := os.MkdirAll(filepath.Dir(loc), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(loc, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("-c", "commit.gpgsign=false", "commit", "-qm", "base")
	r.result.Base = git("rev-parse", "HEAD")
}

func TestDesignBoundedRepair(t *testing.T) {
	a := `{"cluster":"records","failure_modes":"updates","success_habits":"read","efficiency":"concise"}`
	reject := `{"verdict":"reject","violations":["REGRESSION"],"rationale":"limit scope"}`
	accept := `{"verdict":"accept","violations":[],"rationale":"ok"}`
	p := goodProposal()
	j, _ := json.Marshal(p)
	p.Rule = "For ordered events, keep a compact state per key."
	j2, _ := json.Marshal(p)
	for _, tc := range []struct {
		last string
		pass bool
	}{{accept, true}, {reject, false}} {
		t.Run(fmt.Sprint(tc.pass), func(t *testing.T) {
			m := &mentorStub{t: t, answers: []string{a, string(j), reject, string(j2), tc.last}}
			r := newTestRound(t, m)
			r.inc = t.TempDir()
			setupProposalTree(t, r)
			got, ids, cluster, err := r.design(context.Background(), []digest{{Alias: "T01"}}, []TrialResult{{TaskID: "private-value"}}, nil)
			if m.calls != 5 || r.result.Total.Tokens != 70 || tc.pass != (err == nil) {
				t.Fatal(err, m.calls)
			}
			if !tc.pass {
				if _, e := os.Stat(r.cand); !os.IsNotExist(e) {
					t.Fatal("critic rejection wrote source")
				}
				return
			}
			if !reflect.DeepEqual(got, p) || !slices.Equal(ids, []string{"private-value"}) || cluster != "records" {
				t.Fatal(got, ids)
			}
			b, _ := os.ReadFile(filepath.Join(r.inc, "harness/system_prompt.md"))
			if string(b) != "original" {
				t.Fatal("modified control")
			}
			if changes, err := r.candidate(got, "original"); err != nil || changes.Head != r.result.Changes.Head {
				t.Fatal(err)
			}
			if _, err := r.candidate(goodProposal(), "original"); err == nil {
				t.Fatal("reused different patch")
			}
		})
	}
}
