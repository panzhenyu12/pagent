package rsi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestHashDirAndVerifyFixtures(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.go"), []byte("package sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// .git must be ignored by HashDir
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h1, err := HashDir(dir)
	if err != nil {
		t.Fatalf("HashDir failed: %v", err)
	}
	h2, err := HashDir(dir)
	if err != nil || h1 != h2 || len(h1) != 64 {
		t.Fatalf("HashDir not deterministic: h1=%q h2=%q err=%v", h1, h2, err)
	}

	tasks := []TaskSpec{{
		ID:          "t1",
		Prompt:      "fix bug",
		FixtureDir:  dir,
		FixtureHash: h1,
		Grader:      GraderSpec{AnswerRegex: []string{"ok"}},
	}}
	checks, err := VerifyFixtures(tasks, "", true)
	if err != nil || len(checks) != 1 || !checks[0].Matched {
		t.Fatalf("VerifyFixtures expected match, got checks=%+v err=%v", checks, err)
	}

	// Mutating fixture must fail VerifyFixtures
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("mutated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyFixtures(tasks, "", true); err == nil {
		t.Fatal("expected VerifyFixtures to fail after fixture mutation")
	}

	// Missing fixture_hash with requireHash=true must fail closed
	tasks[0].FixtureHash = ""
	if _, err := VerifyFixtures(tasks, "", true); err == nil {
		t.Fatal("expected VerifyFixtures(requireHash=true) to fail when fixture_hash is empty")
	}
}

func TestLoadTasks_FailClosedValidation(t *testing.T) {
	dir := t.TempDir()
	good := `{"id":"t_alpha","prompt":"solve it","grader":{"answer_regex":["done"]}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	tasks, err := LoadTasks(dir)
	if err != nil || len(tasks) != 1 || tasks[0].ID != "t_alpha" {
		t.Fatalf("LoadTasks valid failed: tasks=%+v err=%v", tasks, err)
	}

	// Unknown JSON field must fail closed
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "bad.json"), []byte(`{"id":"t1","prompt":"x","unknown_field":1,"grader":{"answer_regex":["a"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTasks(badDir); err == nil {
		t.Fatal("expected unknown JSON field to fail LoadTasks")
	}

	// Duplicate ID must fail closed
	dupDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dupDir, "1.json"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir, "2.json"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTasks(dupDir); err == nil {
		t.Fatal("expected duplicate task id to fail LoadTasks")
	}
}

func TestGradeAndClassifyError(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "out.txt"), []byte("hello world 42\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := Grade(context.Background(), GraderSpec{
		Kind:           "composite",
		Command:        "cat out.txt",
		StdoutContains: []string{"hello world 42"},
		FilesExist:     []string{"out.txt"},
		FileContains:   map[string]string{"out.txt": "42"},
		AnswerRegex:    []string{`fixed:\s*42`},
		AnswerNotRegex: []string{`DSML`},
	}, workDir, "Result fixed: 42")
	if !res.Passed || res.Score != 1.0 {
		t.Fatalf("expected composite grade pass, got %+v", res)
	}

	// Command timeout must kill process group and fail cleanly
	timeoutRes := Grade(context.Background(), GraderSpec{
		Kind:       "command",
		Command:    "sleep 5",
		TimeoutSec: 1,
	}, workDir, "")
	if timeoutRes.Passed || timeoutRes.Score != 0.0 {
		t.Fatalf("expected timeout grader to fail, got %+v", timeoutRes)
	}

	// ClassifyError checks
	if got := ClassifyError(errors.New("HTTP status 429: rate limit exceeded")); got != ValidityInfraFailure {
		t.Fatalf("429 classified as %q, want infra_failure", got)
	}
	if got := ClassifyError(context.DeadlineExceeded); got != ValidityAgentTimeout {
		t.Fatalf("DeadlineExceeded classified as %q, want agent_timeout", got)
	}
	if got := ClassifyError(errors.New("tool schema mismatch")); got != ValidityAgentError {
		t.Fatalf("tool error classified as %q, want agent_error", got)
	}
}

func TestTrialsJSONLRoundTrip(t *testing.T) {
	temp0 := 0.0
	path := filepath.Join(t.TempDir(), "runs", "trials.jsonl")
	in := []TrialResult{
		{
			TaskID:        "t1",
			TrialIdx:      0,
			Temperature:   &temp0,
			Validity:      ValidityOK,
			WeightedUnits: 1234.5,
			Grade:         GradeResult{Passed: true, Score: 1.0},
		},
	}
	if err := WriteTrialsJSONL(path, in); err != nil {
		t.Fatalf("WriteTrialsJSONL failed: %v", err)
	}
	got, err := ReadTrialsJSONL(path)
	if err != nil {
		t.Fatalf("ReadTrialsJSONL failed: %v", err)
	}
	if len(got) != 1 || got[0].SchemaVersion != TrialSchemaVersion || got[0].Temperature == nil || *got[0].Temperature != 0.0 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
}

// evalStubProvider simulates a multi-step tool-calling agent for RunEval tests.
type evalStubProvider struct {
	mu           sync.Mutex
	calls        int
	seenTools    [][]string
	seenTemps    []*float64
	emitBigRead  bool
	writeContent string
}

func (p *evalStubProvider) Name() string  { return "stub" }
func (p *evalStubProvider) Model() string { return "stub-model" }

func (p *evalStubProvider) Complete(_ context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	p.mu.Lock()
	p.calls++
	callNo := p.calls
	var toolNames []string
	for _, ts := range req.Tools {
		toolNames = append(toolNames, ts.Name)
	}
	p.seenTools = append(p.seenTools, toolNames)
	p.seenTemps = append(p.seenTemps, copyFloatPtr(req.Temperature))
	p.mu.Unlock()

	if len(req.Tools) == 0 {
		return provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "sentinel answer: 42",
			Usage:      provider.NormalizedUsage{UncachedInput: 50, Output: 10},
		}, nil
	}

	if callNo == 1 {
		if p.emitBigRead {
			return provider.TurnResponse{
				StopReason: provider.StopToolUse,
				ToolCalls: []provider.ToolCall{{
					ID:        "c1",
					Name:      "exec",
					Arguments: json.RawMessage(`{"command":"python3 -c 'print(\"line\\n\"*600)'"}`),
				}},
				Usage: provider.NormalizedUsage{UncachedInput: 100, Output: 20},
			}, nil
		}
		return provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls: []provider.ToolCall{{
				ID:        "c1",
				Name:      "write_file",
				Arguments: json.RawMessage(`{"path":"result.txt","content":"` + p.writeContent + `"}`),
			}},
			Usage: provider.NormalizedUsage{UncachedInput: 100, Output: 20},
		}, nil
	}
	if callNo == 2 && p.emitBigRead {
		return provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls: []provider.ToolCall{{
				ID:        "c2",
				Name:      "write_file",
				Arguments: json.RawMessage(`{"path":"result.txt","content":"` + p.writeContent + `"}`),
			}},
			Usage: provider.NormalizedUsage{UncachedInput: 120, CacheRead: 80, Output: 20},
		}, nil
	}
	return provider.TurnResponse{
		StopReason: provider.StopEndTurn,
		Text:       "done",
		Usage:      provider.NormalizedUsage{UncachedInput: 60, CacheRead: 100, Output: 15},
	}, nil
}

func TestRunEval_IsolationToolFreeTraceAndKeptArtifacts(t *testing.T) {
	fixtureDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixtureDir, "seed.txt"), []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeHash, err := HashDir(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}

	tasks := []TaskSpec{
		{
			ID:          "task_coding",
			Prompt:      "write result.txt",
			FixtureDir:  fixtureDir,
			FixtureHash: beforeHash,
			Grader: GraderSpec{
				Kind:         "composite",
				FilesExist:   []string{"result.txt"},
				FileContains: map[string]string{"result.txt": "fixed-ok"},
			},
		},
		{
			ID:       "task_sentinel",
			Prompt:   "pure reasoning: what is 6*7?",
			ToolFree: true,
			Grader: GraderSpec{
				Kind:        "regex",
				AnswerRegex: []string{`42`},
			},
		},
	}

	outDir := t.TempDir()
	temp0 := 0.0
	var mu sync.Mutex
	var createdProviders []*evalStubProvider

	trials, err := RunEval(context.Background(), RunConfig{
		Tasks:         tasks,
		OutDir:        outDir,
		TrialsPerTask: 2,
		Concurrency:   2,
		Temperature:   &temp0,
		ProviderFactory: func(_ context.Context) (provider.Provider, error) {
			sp := &evalStubProvider{emitBigRead: true, writeContent: "fixed-ok"}
			mu.Lock()
			createdProviders = append(createdProviders, sp)
			mu.Unlock()
			return sp, nil
		},
	})
	if err != nil {
		t.Fatalf("RunEval failed: %v", err)
	}
	if len(trials) != 4 {
		t.Fatalf("expected 4 trials (2 tasks x 2 trials), got %d", len(trials))
	}

	// Source fixture MUST remain byte-for-byte untouched!
	afterHash, err := HashDir(fixtureDir)
	if err != nil || afterHash != beforeHash {
		t.Fatalf("source fixture was mutated: before=%s after=%s err=%v", beforeHash, afterHash, err)
	}

	for _, tr := range trials {
		if tr.Validity != ValidityOK || !tr.Grade.Passed {
			t.Fatalf("trial %s#%d failed: validity=%s err=%q grade=%+v", tr.TaskID, tr.TrialIdx, tr.Validity, tr.Error, tr.Grade)
		}
		if tr.Temperature == nil || *tr.Temperature != 0.0 {
			t.Fatalf("trial %s#%d missing temperature=0.0", tr.TaskID, tr.TrialIdx)
		}
		// Per-trial SessionStore JSONL trace must exist and load cleanly.
		events, loadErr := agent.LoadAllSessionEvents(tr.TracePath)
		if loadErr != nil || len(events) == 0 {
			t.Fatalf("trial %s#%d trace missing or unreadable (%s): %v", tr.TaskID, tr.TrialIdx, tr.TracePath, loadErr)
		}
		// Artifacts dir must be preserved after Close() via SetKeepOnClose(true).
		if info, statErr := os.Stat(tr.ArtifactsDir); statErr != nil || !info.IsDir() {
			t.Fatalf("trial %s#%d artifacts dir not preserved (%s): %v", tr.TaskID, tr.TrialIdx, tr.ArtifactsDir, statErr)
		}
		if tr.TaskID == "task_coding" {
			entries, _ := os.ReadDir(tr.ArtifactsDir)
			if len(entries) == 0 {
				t.Fatalf("expected large exec output artifact preserved in %s", tr.ArtifactsDir)
			}
		}
	}

	// Confirm sentinel trials received zero tools and Temperature=0.0 propagated to every provider call.
	sawZeroTools := false
	for _, sp := range createdProviders {
		for _, tools := range sp.seenTools {
			if len(tools) == 0 {
				sawZeroTools = true
			}
		}
		for _, tp := range sp.seenTemps {
			if tp == nil || *tp != 0.0 {
				t.Fatalf("expected Temperature=0.0 on every provider call, got %v", tp)
			}
		}
	}
	if !sawZeroTools {
		t.Fatal("expected ToolFree sentinel task to invoke provider with 0 tools")
	}
}

func TestSummarizeComparePairedAndCalibrate(t *testing.T) {
	inc := []TrialResult{
		{TaskID: "t1", TrialIdx: 0, Validity: ValidityOK, WeightedUnits: 100, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t1", TrialIdx: 1, Validity: ValidityOK, WeightedUnits: 100, Grade: GradeResult{Passed: false, Score: 0}},
		{TaskID: "t1", TrialIdx: 2, Validity: ValidityInfraFailure, WeightedUnits: 0},
		{TaskID: "t2", TrialIdx: 0, Validity: ValidityAgentError, WeightedUnits: 100},
		{TaskID: "t2", TrialIdx: 1, Validity: ValidityOK, WeightedUnits: 100, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t2", TrialIdx: 2, Validity: ValidityOK, WeightedUnits: 100, Grade: GradeResult{Passed: false, Score: 0}},
	}
	cand := []TrialResult{
		{TaskID: "t1", TrialIdx: 0, Validity: ValidityOK, WeightedUnits: 90, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t1", TrialIdx: 1, Validity: ValidityOK, WeightedUnits: 90, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t1", TrialIdx: 2, Validity: ValidityOK, WeightedUnits: 90, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t2", TrialIdx: 0, Validity: ValidityOK, WeightedUnits: 90, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t2", TrialIdx: 1, Validity: ValidityOK, WeightedUnits: 90, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t2", TrialIdx: 2, Validity: ValidityOK, WeightedUnits: 90, Grade: GradeResult{Passed: false, Score: 0}},
	}

	// Summarize: 5 valid trials in inc (1 infra_failure excluded, 1 agent_error counts as 0.0 -> 2/5 = 0.4).
	sum := Summarize(inc)
	if sum.ValidTrials != 5 || sum.InfraFailures != 1 || sum.AgentErrors != 1 || math.Abs(sum.PassRate-0.4) > 1e-9 {
		t.Fatalf("unexpected Summarize(inc): %+v", sum)
	}

	// ComparePaired: pair (t1,2) dropped due to inc infra_failure -> 5 valid pairs, missing_fraction = 1/6.
	cmp := ComparePaired(inc, cand, 0.20)
	if cmp.Invalid || cmp.ValidPairs != 5 || cmp.DroppedPairs != 1 {
		t.Fatalf("unexpected ComparePaired: %+v", cmp)
	}
	// inc valid scores = [1,0,0,1,0] (2/5=0.4); cand valid scores = [1,1,1,1,0] (4/5=0.8) -> DeltaS=+0.4, DeltaC=-0.1.
	if math.Abs(cmp.DeltaS-0.4) > 1e-9 || math.Abs(cmp.DeltaC-(-0.1)) > 1e-9 {
		t.Fatalf("unexpected deltas: DeltaS=%.4f DeltaC=%.4f", cmp.DeltaS, cmp.DeltaC)
	}

	// Calibrate: deterministic with fixed seed, InTargetBand=true (passRate=0.4), delta >= 1.5*q.
	c1, err := Calibrate(inc, 1.8, 2000, 42)
	if err != nil {
		t.Fatalf("Calibrate failed: %v", err)
	}
	c2, err := Calibrate(inc, 1.8, 2000, 42)
	if err != nil {
		t.Fatalf("Calibrate second run failed: %v", err)
	}
	if c1 != c2 {
		t.Fatalf("Calibrate not deterministic: %+v vs %+v", c1, c2)
	}
	if !c1.InTargetBand || c1.ValidTrials != 5 || c1.Delta < 1.5*c1.Quantum-1e-12 {
		t.Fatalf("unexpected calibration result: %+v", c1)
	}

	// Zero-variance trials must hit exact 1.5*q floor!
	zeroVar := []TrialResult{
		{TaskID: "t1", TrialIdx: 0, Validity: ValidityOK, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t1", TrialIdx: 1, Validity: ValidityOK, Grade: GradeResult{Passed: true, Score: 1}},
		{TaskID: "t2", TrialIdx: 0, Validity: ValidityOK, Grade: GradeResult{Passed: false, Score: 0}},
		{TaskID: "t2", TrialIdx: 1, Validity: ValidityOK, Grade: GradeResult{Passed: false, Score: 0}},
	}
	cz, err := Calibrate(zeroVar, 1.8, 1000, 7)
	if err != nil {
		t.Fatal(err)
	}
	wantFloor := 1.5 * (1.0 / 4.0)
	if cz.SEWithin != 0 || math.Abs(cz.Delta-wantFloor) > 1e-12 {
		t.Fatalf("expected zero-variance delta to hit 1.5*q floor (%.4f), got se=%.4f delta=%.4f", wantFloor, cz.SEWithin, cz.Delta)
	}
}
