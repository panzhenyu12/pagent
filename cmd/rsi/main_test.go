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

func TestRSICLI_SmokeAndCalibrate(t *testing.T) {
	tmp := t.TempDir()
	fixtureDir := filepath.Join(tmp, "fixtures", "t1")
	if err := os.MkdirAll(fixtureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtureDir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := rsi.HashDir(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}

	tasksDir := filepath.Join(tmp, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskJSON := `{
		"id": "smoke_t1",
		"prompt": "inspect main.go",
		"fixture_dir": "fixtures/t1",
		"fixture_hash": "` + hash + `",
		"grader": {"kind": "regex", "answer_regex": ["ok"]}
	}`
	if err := os.WriteFile(filepath.Join(tasksDir, "smoke_t1.json"), []byte(taskJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. rsi smoke --assert-fixture-unchanged succeeds on clean fixture
	var out, errBuf bytes.Buffer
	if err := runCLI(context.Background(), []string{
		"smoke", "-tasks", tasksDir, "-base-dir", tmp, "-assert-fixture-unchanged",
	}, &out, &errBuf); err != nil {
		t.Fatalf("rsi smoke failed: %v", err)
	}
	if !strings.Contains(out.String(), hash) {
		t.Fatalf("expected smoke output to include fixture hash %s, got:\n%s", hash, out.String())
	}

	// 2. Mutating fixture causes --assert-fixture-unchanged to fail closed
	if err := os.WriteFile(filepath.Join(fixtureDir, "main.go"), []byte("package main // tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runCLI(context.Background(), []string{
		"smoke", "-tasks", tasksDir, "-base-dir", tmp, "-assert-fixture-unchanged",
	}, &out, &errBuf); err == nil {
		t.Fatal("expected rsi smoke --assert-fixture-unchanged to fail after fixture mutation")
	}

	// 3. rsi calibrate reads trials.jsonl and emits calibration.json
	trialsPath := filepath.Join(tmp, "trials.jsonl")
	calPath := filepath.Join(tmp, "calibration.json")
	trials := []rsi.TrialResult{
		{TaskID: "t1", TrialIdx: 0, Validity: rsi.ValidityOK, Grade: rsi.GradeResult{Passed: true, Score: 1}},
		{TaskID: "t1", TrialIdx: 1, Validity: rsi.ValidityOK, Grade: rsi.GradeResult{Passed: false, Score: 0}},
		{TaskID: "t2", TrialIdx: 0, Validity: rsi.ValidityOK, Grade: rsi.GradeResult{Passed: true, Score: 1}},
		{TaskID: "t2", TrialIdx: 1, Validity: rsi.ValidityOK, Grade: rsi.GradeResult{Passed: false, Score: 0}},
	}
	if err := rsi.WriteTrialsJSONL(trialsPath, trials); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runCLI(context.Background(), []string{
		"calibrate", "-in", trialsPath, "-out", calPath, "-z", "1.8", "-resamples", "1000", "-seed", "42",
	}, &out, &errBuf); err != nil {
		t.Fatalf("rsi calibrate failed: %v", err)
	}
	var cal rsi.CalibrationResult
	if err := json.Unmarshal(out.Bytes(), &cal); err != nil {
		t.Fatalf("decode calibrate output: %v", err)
	}
	if !cal.InTargetBand || cal.Tasks != 2 || cal.ValidTrials != 4 || cal.Delta < 1.5*cal.Quantum-1e-12 {
		t.Fatalf("unexpected calibrate output: %+v", cal)
	}
	if _, err := os.Stat(calPath); err != nil {
		t.Fatalf("expected calibration.json written at %s: %v", calPath, err)
	}
}

func TestAnalyzeLocalTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.jsonl")
	const trace = `{"type":"message","message":{"role":"user","content":"private"}}
{"type":"message","message":{"role":"assistant","tool_calls":[{"id":"a","name":"read","arguments":{"x":1,"y":2}},{"id":"b","name":"read","arguments":{"y":2,"x":1}}]}}
{"type":"message","message":{"role":"tool","tool_results":[{"call_id":"a","is_error":true},{"call_id":"b","is_error":true},{"call_id":"c","is_error":true}]},"tool_results":[{"call_id":"b","outcome":"guard_blocked"},{"call_id":"c","outcome":"user_denied"}]}
{"type":"step","step":{"usage":{"output":7}}}
{"type":"turn","turn":{"stopped_by_guard":true,"error":"private"}}
{"type":"snapshot","snapshot":[]}
{"type":"usage","usage":{"output":2}}
{"type":"message","message":{"role":"assistant","tool_calls":[{"id":"c","name":"read","arguments":{"x":1,"y":2}}]}}
`
	if err := os.WriteFile(path, []byte(trace), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runCLI(context.Background(), []string{"analyze", "-in", path}, &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sessions", "turns", "turn_errors", "guard_stops", "steps", "repeated_calls", "tool_errors", "blocked", "denied"} {
		if !strings.Contains(out.String(), `"`+key+`": 1`) {
			t.Fatal(key, out.String())
		}
	}
	if !strings.Contains(out.String(), `"output": 9`) || strings.Contains(out.String(), "private") {
		t.Fatal(out.String())
	}
}
