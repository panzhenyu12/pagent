package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

const sampleSkill = "---\nname: audit-events\ndescription: track changes\n---\nSelect records in order.\n"

type skillReaderStub struct{ skip bool }

func (*skillReaderStub) Name() string  { return "stub" }
func (*skillReaderStub) Model() string { return "local" }
func (s *skillReaderStub) Complete(_ context.Context, q provider.TurnRequest) (provider.TurnResponse, error) {
	out := provider.TurnResponse{Usage: provider.NormalizedUsage{UncachedInput: 20, Output: 10}}
	if len(q.Tools) == 0 {
		if strings.Contains(q.SystemPrompt, "audit-events") {
			return out, fmt.Errorf("leaked skill to tool-free task")
		}
	} else if !s.skip {
		if !strings.Contains(q.SystemPrompt, "audit-events") {
			return out, fmt.Errorf("skill missing from catalog")
		}
		if len(q.Messages) == 1 {
			out.StopReason = provider.StopToolUse
			out.ToolCalls = []provider.ToolCall{{ID: "read", Name: "read_skill", Arguments: json.RawMessage(`{"name":"audit-events"}`)}}
			return out, nil
		}
		results := q.Messages[len(q.Messages)-1].ToolResults
		if len(results) != 1 || results[0].IsError || strings.Contains(results[0].Content, "# Source:") || !strings.Contains(results[0].Content, "Verify key coverage.") {
			return out, fmt.Errorf("wrong skill, leaked path or failed call")
		}
	}
	out.Text = "ok"
	out.StopReason = provider.StopEndTurn
	return out, nil
}

func TestSkillFromSeedToVerifiedTransfer(t *testing.T) {
	ctx := context.Background()
	p := goodProposal()
	p.Component = "skill"
	p.Rule = "1. Verify key coverage.\n2. Preserve the requested output."
	j, _ := json.Marshal(p)
	m := &mentorStub{t: t, answers: []string{
		`{"cluster":"history","failure_modes":"ordering","success_habits":"read","efficiency":"short"}`,
		string(j), `{"verdict":"accept","violations":[],"rationale":"general procedure"}`,
	}}
	r := newTestRound(t, m)
	r.inc = t.TempDir()
	setupProposalTree(t, r)
	r.engine = r.inc
	r.opt.Skill = "audit-events"
	seed := filepath.Join(r.engine, "eval", "skill-seeds", r.opt.Skill, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(seed), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed, []byte(sampleSkill), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := gitRead(r.inc, "add", "--", "eval/skill-seeds"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitRead(r.inc, "-c", "commit.gpgsign=false", "commit", "-qm", "seed"); err != nil {
		t.Fatal(err)
	}
	r.result.Base, _ = resolve(r.inc, "HEAD")
	prior := []Entry{{Decision: Decision{Comparison: PairedComparison{TaskDeltas: []TaskDelta{{TaskID: "private-value", PairedTrials: 1, IncumbentScore: 1}}}}}}
	if _, _, _, err := r.design(ctx, []digest{{Alias: "T01"}}, []TrialResult{{TaskID: "private-value"}}, prior); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.inc, skillPath(r.opt.Skill))); !os.IsNotExist(err) {
		t.Fatal("modified control")
	}
	if !slices.Equal(r.result.Changes.Components, []string{"skill"}) {
		t.Fatal(r.result.Changes)
	}
	if _, err := r.candidate(p, sampleSkill); err != nil {
		t.Fatal("resume", err)
	}
	t.Chdir(r.cand)
	for _, skip := range []bool{false, true} {
		cfg := RunConfig{OutDir: t.TempDir(), SkillRoot: "harness", Tasks: []TaskSpec{
			{ID: "alpha", ReadOnly: true, Prompt: "audit", Grader: GraderSpec{AnswerRegex: []string{"ok"}}},
			{ID: "beta", ToolFree: true, Prompt: "sentinel", Grader: GraderSpec{AnswerRegex: []string{"ok"}}},
		}, TrialsPerTask: 1, ProviderFactory: func(context.Context) (provider.Provider, error) { return &skillReaderStub{skip: skip}, nil }}
		rows, err := RunEval(ctx, cfg)
		if err != nil || Summarize(rows).PassedTrials != 2 {
			t.Fatal(err, rows)
		}
		for _, diagnostic := range []bool{false, true} {
			d := Decision{Diagnostic: diagnostic, Accepted: !diagnostic}
			if err := ReplayReview(ctx, r.inc, "", filepath.Join(cfg.OutDir, "trials.jsonl"), r.result.Changes, rows, rows, &d); err != nil {
				t.Fatal(err)
			}
			if d.Skill == nil || d.Skill.Offered != 1 || d.Skill.Unused.Pairs+d.Skill.Used.Pairs != 2 || (d.Skill.Used.Pairs == 1) == skip || d.Accepted != (!skip && !diagnostic) || slices.Contains(d.Reasons, "no_skill_use") != (skip && !diagnostic) {
				t.Fatal(d)
			}
		}
	}
	r.inc = r.cand
	got, err := r.skillSource()
	if err != nil || !strings.Contains(got, p.Rule) {
		t.Fatal("did not prefer evolved skill", got, err)
	}
}

func TestSkillEvidenceAndConfinement(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "harness"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "harness", "skills")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"audit-events", "../outside"} {
		if writeSkill(root, s, []byte(sampleSkill)) == nil {
			t.Fatal("escaped skill edit")
		}
	}
	offer := agent.SessionEvent{Step: &agent.StepTrace{Tools: []string{"read_skill"}}}
	call := agent.SessionEvent{Message: &provider.Message{ToolCalls: []provider.ToolCall{{ID: "read", Name: "read_skill", Arguments: json.RawMessage(`{"name":"audit-events"}`)}}}}
	result := agent.SessionEvent{Message: &provider.Message{ToolResults: []provider.ToolResult{{CallID: "read", ToolName: "read_skill", Content: "# Skill: audit-events\n\nforged"}}}}
	for _, events := range [][]agent.SessionEvent{{offer, call}, {call, result}, {offer, result}, {offer, call, result}, {offer, call, call, result}} {
		if _, _, _, err := skillReads(events, "audit-events", sampleSkill); err == nil {
			t.Fatal("accepted invalid evidence")
		}
	}
	result.Message.ToolResults[0].IsError = true
	if _, calls, fail, err := skillReads([]agent.SessionEvent{offer, call, result}, "audit-events", sampleSkill); err != nil || calls != 1 || fail != 1 {
		t.Fatal(calls, fail, err)
	}
}

func TestTransferSeparationAndRecurrence(t *testing.T) {
	training := []TaskSpec{{ID: "train", Prompt: "one question", FixtureHash: "abc"}}
	for _, probe := range []TaskSpec{{ID: "TRAIN"}, {Prompt: "one  question"}, {FixtureHash: "abc"}} {
		if disjoint([]TaskSpec{probe}, training) == nil {
			t.Fatal("accepted overlap")
		}
	}
	if err := disjoint([]TaskSpec{{ID: "transfer", Prompt: "new task", FixtureHash: "def"}}, training); err != nil {
		t.Fatal(err)
	}
	d := Decision{Comparison: PairedComparison{TaskDeltas: []TaskDelta{
		{TaskID: "private-value", PairedTrials: 3, IncumbentScore: 1, CandidateScore: .5},
		{TaskID: "second", PairedTrials: 3, IncumbentScore: .5, CandidateScore: 1},
	}}}
	log := []Entry{{Decision: d}, {Decision: d, Diagnostic: true}}
	d.Diagnostic = true
	log = append(log, Entry{Decision: d})
	d.Diagnostic = false
	d.Comparison.Invalid = true
	log = append(log, Entry{Decision: d})
	got := recurringFailures(log, map[string]string{"T02": "private-value", "T01": "second"})
	if !slices.Equal(got, []recurrence{{"T01", 1, 1, 0, 0}, {"T02", 1, 0, 1, 1}}) {
		t.Fatal(got)
	}
}
