package rsi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/childenv"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestEngineeringTrialAndAudit(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "eval", "example.dev")
	work := filepath.Join(root, "eval", "fixtures", "example")
	for _, d := range []string{dir, work} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Compile and run a tiny real Go test on a file written by the stub.
	for name, data := range map[string]string{
		"go.mod": "module example.test/review\n\ngo 1.22\n",
		"result_test.go": `package review
 import("testing";"os")
 func TestContent(t *testing.T){
 b,e:=os.ReadFile("result.txt")
 if e!=nil||string(b)!="fixed-ok"||os.Getenv("PRIVATE_API_KEY")!=""{t.Fatal("wrong environment or file")}
 }`,
	} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PRIVATE_API_KEY", "hidden")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	sum, err := HashDir(work)
	if err != nil {
		t.Fatal(err)
	}
	spec := TaskSpec{ID: "case", Prompt: "fix the failing test", FixtureDir: "../fixtures/example", FixtureHash: sum, TimeoutSec: 300, Grader: GraderSpec{TimeoutSec: 120, Command: "go test -count=1 ./...", StdoutContains: []string{"ok"}, FilesExist: []string{"result.txt"}, FileContains: map[string]string{"result.txt": "fixed-ok"}, AnswerRegex: []string{"done"}}}
	if err = save(filepath.Join(dir, "case.json"), spec); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../example.dev", "missing", "example.dev"} {
		if _, err := loadSuite(root, name, false, false); err == nil {
			t.Fatal("unapproved suite", name)
		}
	}
	tasks, err := loadSuite(root, "example.dev", false, true)
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{Tasks: tasks, Harness: h, HarnessCommit: "1234567", TrialsPerTask: 1, Concurrency: 1, ThinkingLevel: provider.ThinkingMedium, PolicyProvider: "stub", PolicyModel: "stub-model", MaxOutputTokens: 2233, MaxSteps: 8, MaxRepeat: 2, Budget: 19000, OutDir: t.TempDir(), ProviderFactory: func(context.Context) (provider.Provider, error) {
		return &evalStubProvider{writeContent: "fixed-ok"}, nil
	}}
	rows, err := RunEval(ctx, cfg)
	if err != nil || len(rows) != 1 || !rows[0].Grade.Passed {
		t.Fatal(rows, err)
	}
	if err = WriteTrialsJSONL(filepath.Join(cfg.OutDir, "trials.jsonl"), rows); err != nil {
		t.Fatal(err)
	}
	if got, _ := HashDir(work); got != sum {
		t.Fatal("modified fixture")
	}
	p := protocol{run: cfg, patterns: []featurePattern{{"engineering", []string{"test"}}}}
	audit := func() ([]digest, error) {
		_, d, e := auditBatch(ctx, cfg.OutDir, cfg.HarnessCommit, h.Fingerprint, tasks, 1, false, p)
		return d, e
	}
	d, err := audit()
	if err != nil || d[0].Writes == 0 || !slices.Contains(d[0].Features, "engineering") {
		t.Fatal(d, err)
	}
	p.run.PolicyModel = "different"
	if _, err = audit(); err == nil {
		t.Fatal("accepted mixed models")
	}
	p.run = cfg
	p.run.Budget++
	if _, err = audit(); err == nil {
		t.Fatal("accepted mixed budgets")
	}
	rows[0].Grade.Checks = rows[0].Grade.Checks[1:]
	if checkGrade(ctx, spec.Grader, rows[0]) {
		t.Fatal("incomplete grading record")
	}
}

func TestCredentialsAndProfiles(t *testing.T) {
	t.Setenv("PRIVATE_API_KEY", "private")
	t.Setenv("MY_ACCESS_TOKEN", "token")
	out, e := tool.NewExecTool(t.TempDir()).Handler(context.Background(), []byte(`{"command":"test -z \"$PRIVATE_API_KEY$MY_ACCESS_TOKEN\""}`))
	if e != nil || !strings.HasPrefix(out, "exit_code: 0") {
		t.Fatal(out, e)
	}
	t.Setenv("ANTHROPIC_API_KEY", "test")
	t.Setenv("OPENAI_RESPONSES_API_KEY", "other")
	t.Chdir("../..")
	o, err := LoadOptions("rsi.json")
	if err != nil {
		t.Fatal(err)
	}
	o.Policy, o.Thinking, o.TaskBudget, o.MaxTokens = "claude:alt-model", "off", 23456, 1234
	p, err := o.protocol(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env := childenv.Filter([]string{"ANTHROPIC_API_KEY=test", "OPENAI_RESPONSES_API_KEY=other", "PATH=path", "GH_TOKEN=private"}, p.key)
	if !slices.Equal(env, []string{"ANTHROPIC_API_KEY=test", "PATH=path"}) || p.expected().PolicyModel != "alt-model" || p.expected().Thinking != "off" || !slices.Contains(p.arguments(o), "23456") || !slices.Contains(p.arguments(o), "1234") {
		t.Fatal(p.expected(), env)
	}
	if _, err = loadSuite(".", "heldout", false, true); err == nil {
		t.Fatal("accepted diagnostic training data")
	}
}

func TestTaskIdentityIndependentOfPolicy(t *testing.T) {
	a := sample("one", 0, 1, 10)
	b := a
	b.PolicyModel, b.Thinking, b.Limits = "another", provider.ThinkingMedium, "11/70000/3/1234"
	if TaskSet([]TrialResult{a}) != TaskSet([]TrialResult{b}) {
		t.Fatal("task changed with model")
	}
	if _, err := Select([]TrialResult{a}, []TrialResult{b}, SelectionOptions{}); err == nil {
		t.Fatal("mixed models within a comparison")
	}
	state := NextRound([]Entry{{Suite: "old", Decision: Decision{Comparison: PairedComparison{IncumbentScore: 1}}}, {Suite: "new", Decision: Decision{Comparison: PairedComparison{IncumbentScore: .3}}}}, 12)
	if state.BestScore != .3 || state.Completed != 2 {
		t.Fatal(state)
	}
}
func TestSkillProcedure(t *testing.T) {
	const old = "---\nname: repair\ndescription: diagnose builds\n---\nUse the compiler. Run a focused test.\n"
	p := goodProposal()
	p.Component = "skill"
	p.Rule = "1. Check the .go or .py source.\n2. Verify the .json and .md documentation."
	if _, reason := preflight(p, nil, map[string]string{"T01": "task"}, false, old); reason != "" {
		t.Fatal(reason)
	}
	path, b, e := renderSkill("repair", old, p)
	if e != nil || path != "harness/skills/repair/SKILL.md" || !strings.HasPrefix(string(b), strings.Split(old, "Use the compiler")[0]) {
		t.Fatal(path, e)
	}
	if _, _, err := renderSkill("../bad", old, p); err == nil {
		t.Fatal("unsafe target")
	}
	p.Rule = "Use eval/grader.py"
	if _, why := preflight(p, nil, map[string]string{"T01": "task"}, false, old); why == "" {
		t.Fatal("leaked grader")
	}
}

func TestPortableLessons(t *testing.T) {
	history := []Entry{
		{Lesson: "Preserve event order.", Model: "private-model", ID: "private-task", Decision: Decision{Accepted: true}},
		{Lesson: "Repeat the scan.", Problem: "private-cluster"},
		{Lesson: "Recompute subtotals.", Decision: Decision{Tool: &ToolReport{}}},
		{Lesson: "private audit", Diagnostic: true},
		{Lesson: "private invalid", Decision: Decision{Comparison: PairedComparison{Invalid: true}}},
		{Lesson: "read .env"},
	}
	notes, err := Lessons(history)
	if err != nil || strings.Contains(notes, "private") || strings.Contains(notes, ".env") || strings.Count(notes, "\n") != 3 || !strings.Contains(notes, "Revalidate before reuse: Preserve event order.") || !strings.Contains(notes, "Do not assume a benefit: Repeat the scan.") || !strings.Contains(notes, "Untested procedure: Recompute subtotals.") {
		t.Fatal(notes, err)
	}
	if _, err = Lessons([]Entry{{Model: "old-model", Problem: "not a reviewed procedure"}}); err == nil {
		t.Fatal("exported model metadata as experience")
	}
}

func TestCheckTrialLimits(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	p := protocol{run: RunConfig{MaxSteps: 1, MaxRepeat: 1, Budget: 100, MaxOutputTokens: 100}}
	if err := p.checkLimits(h); err != nil {
		t.Fatal(err)
	}
	p.run.MaxSteps = 1000000
	if p.checkLimits(h) == nil {
		t.Fatal("silent step clamp")
	}
	p.run.MaxSteps = 1
	p.run.MaxOutputTokens = harness.MaxOutputTokens + 1
	if p.checkLimits(h) == nil {
		t.Fatal("silent token clamp")
	}
}

func TestResolveModelsFromEnvironment(t *testing.T) {
	env := provider.EnvConfig{OpenAIChatBaseURL: "https://example.invalid", OpenAIChatModel: "new-model", AnthropicModel: "local-alt"}
	o := EvolutionOptions{Execution: Execution{Policy: "chat"}, Mentor: "policy"}
	o.ResolveModels(env)
	if o.Policy != "chat:new-model" || o.Mentor != o.Policy || env.PolicyKey("openai_responses", "new-model") != "OPENAI_CHAT_API_KEY" {
		t.Fatal(o)
	}
	env.OpenAIResponsesModel = "new-model"
	o.Policy, o.Mentor = "responses", "claude"
	o.ResolveModels(env)
	if o.Policy != "responses:new-model" || o.Mentor != "claude:local-alt" || env.PolicyKey("openai_responses", "new-model") != "OPENAI_RESPONSES_API_KEY" {
		t.Fatal(o)
	}
}
