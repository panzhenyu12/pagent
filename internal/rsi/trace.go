package rsi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// TrialSchemaVersion is the current schema_version stamped onto TrialResult JSONL records.
const TrialSchemaVersion = 1

// TrialResult is the immutable per-trial evaluation record written to trials.jsonl.
// It links to the full per-step SessionStore JSONL trace and preserved raw artifacts.
type TrialResult struct {
	SchemaVersion      int                      `json:"schema_version"`
	TaskID             string                   `json:"task_id"`
	TaskFingerprint    string                   `json:"task_fingerprint,omitempty"`
	Thinking           provider.ThinkingLevel   `json:"thinking,omitempty"`
	Limits             string                   `json:"eval_limits,omitempty"`
	TrialIdx           int                      `json:"trial_idx"`
	Critical           bool                     `json:"critical,omitempty"`
	Diagnostic         bool                     `json:"diagnostic,omitempty"`
	ToolFree           bool                     `json:"tool_free,omitempty"`
	HarnessCommit      string                   `json:"harness_commit,omitempty"`
	HarnessFingerprint string                   `json:"harness_fingerprint,omitempty"`
	PolicyProvider     string                   `json:"policy_provider,omitempty"`
	PolicyModel        string                   `json:"policy_model,omitempty"`
	Temperature        *float64                 `json:"temperature,omitempty"`
	FixtureHash        string                   `json:"fixture_hash,omitempty"`
	SessionID          string                   `json:"session_id,omitempty"`
	TracePath          string                   `json:"trace_path,omitempty"`
	ArtifactsDir       string                   `json:"artifacts_dir,omitempty"`
	Answer             string                   `json:"answer,omitempty"`
	Steps              int                      `json:"steps"`
	StoppedByGuard     bool                     `json:"stopped_by_guard,omitempty"`
	StopReason         string                   `json:"stop_reason,omitempty"`
	Truncated          bool                     `json:"truncated,omitempty"`
	Compacted          bool                     `json:"compacted,omitempty"`
	Usage              provider.NormalizedUsage `json:"usage"`
	WeightedUnits      float64                  `json:"weighted_units"`
	DurationMs         int64                    `json:"duration_ms"`
	Validity           Validity                 `json:"validity"`
	Grade              GradeResult              `json:"grade"`
	Error              string                   `json:"error,omitempty"`
}

// EffectiveScore returns the trial's score when included in evaluation denominators:
// 0.0 for agent_timeout / agent_error, or Grade.Score for ValidityOK.
func (r TrialResult) EffectiveScore() float64 {
	if r.Validity != ValidityOK {
		return 0.0
	}
	return r.Grade.Score
}

// WriteTrialsJSONL writes trials as newline-delimited JSON, creating parent directories.
func WriteTrialsJSONL(path string, trials []TrialResult) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create dir for %q: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open %q: %w", path, err)
	}
	defer f.Close()

	w := bufio.NewWriter(f)
	for i := range trials {
		rec := trials[i]
		if rec.SchemaVersion == 0 {
			rec.SchemaVersion = TrialSchemaVersion
		}
		line, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("marshal trial %s#%d: %w", rec.TaskID, rec.TrialIdx, err)
		}
		if _, err := w.Write(line); err != nil {
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			return err
		}
	}
	return w.Flush()
}

// ReadTrialsJSONL loads all TrialResult records from a JSONL file.
func ReadTrialsJSONL(path string) ([]TrialResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open trials jsonl %q: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var out []TrialResult
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec TrialResult
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("parse trials jsonl %q line %d: %w", path, lineNo, err)
		}
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan trials jsonl %q: %w", path, err)
	}
	return out, nil
}
