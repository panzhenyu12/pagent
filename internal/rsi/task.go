// Package rsi implements the offline evaluation, fixture-freezing, statistical
// calibration, and (in M3+) regularized recursive self-improvement engine for pagent.
package rsi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// DefaultTaskTimeoutSec is the per-trial agent timeout when TaskSpec.TimeoutSec <= 0.
	DefaultTaskTimeoutSec = 120
	// DefaultGraderTimeoutSec is the per-grader command timeout when GraderSpec.TimeoutSec <= 0.
	DefaultGraderTimeoutSec = 30
)

// TaskSpec defines a single frozen evaluation task loaded from eval/tasks/*.json
// or eval/heldout/*.json.
type TaskSpec struct {
	ID          string     `json:"id"`
	Title       string     `json:"title,omitempty"`
	Prompt      string     `json:"prompt"`
	FixtureDir  string     `json:"fixture_dir,omitempty"`
	FixtureHash string     `json:"fixture_hash,omitempty"`
	Critical    bool       `json:"critical,omitempty"`
	Diagnostic  bool       `json:"diagnostic,omitempty"`
	ReadOnly    bool       `json:"read_only,omitempty"` // restrict the agent to fixture reads and searches
	ToolFree    bool       `json:"tool_free,omitempty"` // true for pure-reasoning sentinel tasks (no tools)
	TimeoutSec  int        `json:"timeout_sec,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	Grader      GraderSpec `json:"grader"`

	// SourcePath records the JSON file path this task was loaded from (for relative FixtureDir resolution).
	SourcePath string `json:"-"`
}

func (t TaskSpec) fingerprint() string {
	data, _ := json.Marshal(t)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// EffectiveTimeoutSec returns the positive per-trial timeout in seconds.
func (t TaskSpec) EffectiveTimeoutSec() int {
	if t.TimeoutSec <= 0 {
		return DefaultTaskTimeoutSec
	}
	return t.TimeoutSec
}

// GraderSpec specifies deterministic grading rules executed after a trial completes.
type GraderSpec struct {
	Kind           string            `json:"kind,omitempty"` // "command" | "regex" | "composite"
	Command        string            `json:"command,omitempty"`
	ExpectExit     *int              `json:"expect_exit,omitempty"` // nil defaults to 0 when Command != ""
	StdoutContains []string          `json:"stdout_contains,omitempty"`
	AnswerRegex    []string          `json:"answer_regex,omitempty"`
	AnswerNotRegex []string          `json:"answer_not_regex,omitempty"`
	FilesExist     []string          `json:"files_exist,omitempty"`
	FileContains   map[string]string `json:"file_contains,omitempty"`
	TimeoutSec     int               `json:"timeout_sec,omitempty"`
}

// EffectiveTimeoutSec returns the positive grader command timeout in seconds.
func (g GraderSpec) EffectiveTimeoutSec() int {
	if g.TimeoutSec <= 0 {
		return DefaultGraderTimeoutSec
	}
	return g.TimeoutSec
}

// HasChecks reports whether at least one deterministic check is configured.
func (g GraderSpec) HasChecks() bool {
	return strings.TrimSpace(g.Command) != "" ||
		len(g.StdoutContains) > 0 ||
		len(g.AnswerRegex) > 0 ||
		len(g.AnswerNotRegex) > 0 ||
		len(g.FilesExist) > 0 ||
		len(g.FileContains) > 0
}

// FixtureCheck captures the deterministic hash verification result for one task fixture.
type FixtureCheck struct {
	TaskID       string `json:"task_id"`
	FixtureDir   string `json:"fixture_dir,omitempty"`
	ExpectedHash string `json:"expected_hash,omitempty"`
	ActualHash   string `json:"actual_hash,omitempty"`
	Matched      bool   `json:"matched"`
}

// HashDir computes a deterministic SHA-256 hex digest over all regular files in dir
// sorted by slash-normalized relative path, skipping ".git" directories.
// Symlinks are rejected (fail-closed) so fixtures cannot escape their directory.
func HashDir(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("stat fixture dir %q: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("fixture path %q is not a directory", dir)
	}

	var relPaths []string
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("fixture dir %q contains forbidden symlink %q", dir, path)
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		relPaths = append(relPaths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(relPaths)

	h := sha256.New()
	for _, rel := range relPaths {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		data, err := os.ReadFile(full)
		if err != nil {
			return "", fmt.Errorf("read fixture file %q: %w", rel, err)
		}
		fmt.Fprintf(h, "F %s %d\n", rel, len(data))
		h.Write(data)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// LoadTasks loads all *.json task definitions from dir in deterministic ID order.
// It fails closed on unknown JSON fields, trailing data, duplicate IDs, missing
// required fields, or empty graders.
func LoadTasks(dir string) ([]TaskSpec, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read tasks dir %q: %w", dir, err)
	}

	var jsonFiles []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		jsonFiles = append(jsonFiles, filepath.Join(dir, e.Name()))
	}
	sort.Strings(jsonFiles)
	if len(jsonFiles) == 0 {
		return nil, fmt.Errorf("no *.json task files found in %q", dir)
	}

	tasks := make([]TaskSpec, 0, len(jsonFiles))
	seen := make(map[string]string, len(jsonFiles))
	for _, path := range jsonFiles {
		spec, err := loadTaskFile(path)
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[spec.ID]; dup {
			return nil, fmt.Errorf("duplicate task id %q in %q and %q", spec.ID, prev, path)
		}
		seen[spec.ID] = path
		tasks = append(tasks, spec)
	}

	sort.Slice(tasks, func(i, j int) bool {
		return tasks[i].ID < tasks[j].ID
	})
	return tasks, nil
}

func loadTaskFile(path string) (TaskSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return TaskSpec{}, fmt.Errorf("read task %q: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var spec TaskSpec
	if err := dec.Decode(&spec); err != nil {
		return TaskSpec{}, fmt.Errorf("decode task %q: %w", path, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return TaskSpec{}, fmt.Errorf("task %q contains trailing JSON data", path)
	}

	spec.ID = strings.TrimSpace(spec.ID)
	spec.Prompt = strings.TrimSpace(spec.Prompt)
	if spec.ID == "" {
		return TaskSpec{}, fmt.Errorf("task %q: id must not be empty", path)
	}
	if spec.Prompt == "" {
		return TaskSpec{}, fmt.Errorf("task %q (%s): prompt must not be empty", path, spec.ID)
	}
	if spec.TimeoutSec < 0 {
		return TaskSpec{}, fmt.Errorf("task %q (%s): timeout_sec must be >= 0", path, spec.ID)
	}
	if spec.Grader.TimeoutSec < 0 {
		return TaskSpec{}, fmt.Errorf("task %q (%s): grader.timeout_sec must be >= 0", path, spec.ID)
	}
	switch spec.Grader.Kind {
	case "", "command", "regex", "composite":
	default:
		return TaskSpec{}, fmt.Errorf("task %q (%s): unsupported grader.kind %q", path, spec.ID, spec.Grader.Kind)
	}
	if !spec.Grader.HasChecks() {
		return TaskSpec{}, fmt.Errorf("task %q (%s): grader must configure at least one check", path, spec.ID)
	}
	spec.SourcePath = path
	if filepath.Base(filepath.Dir(path)) == "heldout" {
		spec.Diagnostic = true
	}
	return spec, nil
}

// ResolveFixtureDir resolves a task's FixtureDir against baseDir (or the task
// file's parent directory if baseDir is empty). Returns "" if FixtureDir is empty.
func ResolveFixtureDir(task TaskSpec, baseDir string) string {
	fdir := strings.TrimSpace(task.FixtureDir)
	if fdir == "" {
		return ""
	}
	if filepath.IsAbs(fdir) {
		return filepath.Clean(fdir)
	}
	if strings.TrimSpace(baseDir) != "" {
		candidate := filepath.Join(baseDir, fdir)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return filepath.Clean(candidate)
		}
	}
	if task.SourcePath != "" {
		candidate := filepath.Join(filepath.Dir(task.SourcePath), fdir)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return filepath.Clean(candidate)
		}
	}
	if strings.TrimSpace(baseDir) != "" {
		return filepath.Clean(filepath.Join(baseDir, fdir))
	}
	return filepath.Clean(fdir)
}

// VerifyFixtures hashes every task's fixture directory and checks it against
// TaskSpec.FixtureHash. When requireHash is true, any task with a FixtureDir
// must declare a matching FixtureHash (used by `rsi smoke --assert-fixture-unchanged`).
func VerifyFixtures(tasks []TaskSpec, baseDir string, requireHash bool) ([]FixtureCheck, error) {
	checks := make([]FixtureCheck, 0, len(tasks))
	for _, task := range tasks {
		resolved := ResolveFixtureDir(task, baseDir)
		if resolved == "" {
			if task.FixtureHash != "" {
				return checks, fmt.Errorf("task %q declares fixture_hash without fixture_dir", task.ID)
			}
			checks = append(checks, FixtureCheck{TaskID: task.ID, Matched: true})
			continue
		}
		actual, err := HashDir(resolved)
		if err != nil {
			return checks, fmt.Errorf("task %q fixture hash: %w", task.ID, err)
		}
		expected := strings.ToLower(strings.TrimSpace(task.FixtureHash))
		chk := FixtureCheck{
			TaskID:       task.ID,
			FixtureDir:   resolved,
			ExpectedHash: expected,
			ActualHash:   actual,
		}
		if expected == "" {
			if requireHash {
				checks = append(checks, chk)
				return checks, fmt.Errorf("task %q fixture %q is missing frozen fixture_hash (actual=%s)", task.ID, resolved, actual)
			}
			chk.Matched = true
		} else if expected != actual {
			checks = append(checks, chk)
			return checks, fmt.Errorf("task %q fixture hash mismatch: expected %s, got %s", task.ID, expected, actual)
		} else {
			chk.Matched = true
		}
		checks = append(checks, chk)
	}
	return checks, nil
}
