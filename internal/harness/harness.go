// Package harness loads and validates the versioned Harness surface:
// system_prompt.md and config.json. These two files are the only fields
// exposed to the RSI evolution loop; security-sensitive settings (provider
// credentials, approval mode, MCP paths) are intentionally excluded.
//
// Resolution order (later entries win, but only when the file is present):
//  1. Binary-embedded defaults  (harness.DefaultFS)
//  2. ~/.config/pagent/harness  (auto-loaded when the directory exists)
//  3. PAGENT_HARNESS_DIR env    (fail-closed if set but missing/invalid)
//  4. -harness CLI flag         (fail-closed if set but missing/invalid)
//
// Partial overrides are allowed: an external directory may contain only
// system_prompt.md, only config.json, or both; absent files fall back to
// the embedded default for that file. Files that are present but broken are
// always an error — see LoadDir.
package harness

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	harnessfs "github.com/panzhenyu12/pagent/harness"
)

// ── Schema ────────────────────────────────────────────────────────────────────

// Config is the JSON schema for harness/config.json.
// Only policy fields that are safe to evolve are included here.
// Pointer types distinguish "not set" from explicit zero.
type Config struct {
	SchemaVersion int `json:"schema_version"`

	// Provider behaviour
	Provider                 string `json:"provider,omitempty"` // protocol[:model]
	Thinking                 string `json:"thinking,omitempty"` // off|auto|low|medium|high
	WebSearch                *bool  `json:"web_search,omitempty"`
	MaxOutputTokens          *int   `json:"max_output_tokens,omitempty"`
	MaxContinuations         *int   `json:"max_continuations,omitempty"`
	ProgressReviewAfterTools *int   `json:"progress_review_after_tools,omitempty"`
	EvidenceReviewMinTools   *int   `json:"evidence_review_min_tools,omitempty"`
	ToolTimeoutSecs          *int   `json:"tool_timeout_seconds,omitempty"`

	// Loop guard
	Guard GuardConfig `json:"guard,omitempty"`

	// Output guard
	OutputGuard OutputGuardConfig `json:"output_guard,omitempty"`

	Learning LearningConfig `json:"learning,omitempty"`

	// Compaction
	Compaction CompactionConfig `json:"compaction,omitempty"`
}

// LearningConfig controls proposal generation. It never grants permission to save.
type LearningConfig struct {
	AutoMaxRequests      *int   `json:"auto_max_requests,omitempty"`
	TaskReview           *bool  `json:"task_review,omitempty"`
	ReviewChanges        *bool  `json:"review_changes,omitempty"`
	MaxCases             *int   `json:"max_cases,omitempty"`
	OrganizeEvery        *int   `json:"organize_every,omitempty"`
	RetryMaxOutputTokens *int   `json:"retry_max_output_tokens,omitempty"`
	Feedback             *bool  `json:"feedback,omitempty"`
	Mode                 string `json:"mode,omitempty"`
	Auto                 *bool  `json:"auto,omitempty"`
	MinTools             *int   `json:"min_tools,omitempty"`
	MaxOutputTokens      *int   `json:"max_output_tokens,omitempty"`
}

// GuardConfig maps to agent.LoopGuardConfig.
type GuardConfig struct {
	BudgetStop        *bool    `json:"budget_stop,omitempty"`
	MaxSteps          *int     `json:"max_steps,omitempty"`
	MaxWeightedBudget *float64 `json:"max_weighted_budget,omitempty"`
	MaxRepeatCalls    *int     `json:"max_repeat_calls,omitempty"`
}

// OutputGuardConfig maps to tool.OutputGuardConfig.
type OutputGuardConfig struct {
	MaxLines  *int `json:"max_lines,omitempty"`
	MaxBytes  *int `json:"max_bytes,omitempty"`
	HeadLines *int `json:"head_lines,omitempty"`
	TailLines *int `json:"tail_lines,omitempty"`
	HeadBytes *int `json:"head_bytes,omitempty"`
	TailBytes *int `json:"tail_bytes,omitempty"`
}

// CompactionConfig maps to agent.CompactionConfig.
type CompactionConfig struct {
	ModelWindows       map[string]int `json:"model_windows,omitempty"`
	MaxContextTokens   *int           `json:"max_context_tokens,omitempty"`
	TriggerRatio       *float64       `json:"trigger_ratio,omitempty"`
	KeepRecentMessages *int           `json:"keep_recent_messages,omitempty"`
}

// ── Harness ───────────────────────────────────────────────────────────────────

// Harness is the resolved harness surface loaded at startup.
type Harness struct {
	SystemPrompt string
	Config       Config

	// Source describes where this harness was loaded from.
	// "embedded" means the binary default; otherwise an absolute directory path.
	Source string

	// Fingerprint is a stable 8-hex-char prefix of SHA-256 over the canonical
	// (sorted-key JSON + system_prompt) content. Used by M1 Trace and M2 SIM
	// to track which harness version produced a given evaluation result.
	Fingerprint string
}

// WithSystemPrompt derives an isolated variant without mutating the shared configuration.
func (h Harness) WithSystemPrompt(prompt string) *Harness {
	h.SystemPrompt = normalizePrompt(prompt)
	h.Fingerprint = computeFingerprint(&h)
	return &h
}

// ── Loading ───────────────────────────────────────────────────────────────────

// LoadEmbedded loads only the binary-embedded defaults. Never fails unless
// the embed.FS is broken (which is a build error, not a runtime error).
func LoadEmbedded() (*Harness, error) {
	return loadFromFS(harnessfs.DefaultFS, "embedded")
}

// LoadDir loads harness files from dir, falling back to embedded defaults for
// any file that is absent. If explicit is true (the user provided -harness or
// PAGENT_HARNESS_DIR) a missing directory is an error.
//
// Fail-closed rule: anything that is present but broken — a path that is not a
// directory, an unreadable file, an empty system prompt, invalid JSON, an unknown
// field, or an out-of-range value — is always an error, whether the directory was
// given explicitly or auto-detected. Only absence falls back silently; a typo in
// ~/.config/pagent/harness/config.json must never be swallowed, or the user would
// tune a harness that never loaded.
func LoadDir(dir string, explicit bool) (*Harness, error) {
	info, err := os.Stat(dir)
	if err != nil {
		if !explicit && errors.Is(err, fs.ErrNotExist) {
			// Auto-detected optional directory doesn't exist — use embedded.
			return LoadEmbedded()
		}
		return nil, fmt.Errorf("harness directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("harness path %q is not a directory", dir)
	}

	// Read each file from the external directory; fall back to embedded when absent.
	prompt, err := readFileWithFallback(dir, "system_prompt.md")
	if err != nil {
		return nil, err
	}
	prompt = normalizePrompt(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("harness %q: system_prompt.md must not be empty", dir)
	}

	cfgBytes, err := readFileWithFallback(dir, "config.json")
	if err != nil {
		return nil, err
	}

	baseCfg, err := loadEmbeddedConfig()
	if err != nil {
		return nil, err
	}
	overrideCfg, err := parseConfig(cfgBytes)
	if err != nil {
		return nil, fmt.Errorf("harness %q: config.json: %w", dir, err)
	}
	cfg := mergeConfig(baseCfg, overrideCfg)

	abs, _ := filepath.Abs(dir)
	h := &Harness{
		SystemPrompt: prompt,
		Config:       cfg.Limited(),
		Source:       abs,
	}
	h.Fingerprint = computeFingerprint(h)
	return h, nil
}

// Resolve picks the right harness according to the resolution order.
// explicitDir is the value of -harness or PAGENT_HARNESS_DIR (empty = not set).
func Resolve(explicitDir string) (*Harness, error) {
	if explicitDir != "" {
		return LoadDir(explicitDir, true)
	}

	// Auto-detect ~/.config/pagent/harness — optional: an absent directory falls
	// back to embedded, but anything present there must be valid (see LoadDir).
	// 不在此处预先 Stat：否则该路径存在但不是目录时会被静默当成缺失。
	if home, err := os.UserHomeDir(); err == nil {
		return LoadDir(filepath.Join(home, ".config", "pagent", "harness"), false)
	}

	return LoadEmbedded()
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func loadFromFS(fsys fs.ReadFileFS, source string) (*Harness, error) {
	promptBytes, err := fs.ReadFile(fsys, "system_prompt.md")
	if err != nil {
		return nil, fmt.Errorf("embedded harness: system_prompt.md: %w", err)
	}
	prompt := normalizePrompt(string(promptBytes))
	if prompt == "" {
		return nil, fmt.Errorf("embedded harness: system_prompt.md is empty")
	}
	cfgBytes, err := fs.ReadFile(fsys, "config.json")
	if err != nil {
		return nil, fmt.Errorf("embedded harness: config.json: %w", err)
	}
	cfg, err := parseConfig(string(cfgBytes))
	if err != nil {
		return nil, fmt.Errorf("embedded harness: config.json: %w", err)
	}
	h := &Harness{
		SystemPrompt: prompt,
		Config:       cfg.Limited(),
		Source:       source,
	}
	h.Fingerprint = computeFingerprint(h)
	return h, nil
}

func loadEmbeddedConfig() (Config, error) {
	cfgBytes, err := fs.ReadFile(harnessfs.DefaultFS, "config.json")
	if err != nil {
		return Config{}, fmt.Errorf("embedded harness: config.json: %w", err)
	}
	return parseConfig(string(cfgBytes))
}

func normalizePrompt(raw string) string {
	trimmed := strings.TrimRight(raw, "\r\n")
	if strings.TrimSpace(trimmed) == "" {
		return ""
	}
	return trimmed
}

func mergeConfig(base, over Config) Config {
	out := base
	if over.SchemaVersion != 0 {
		out.SchemaVersion = over.SchemaVersion
	}
	if over.Provider != "" {
		out.Provider = over.Provider
	}
	if over.Thinking != "" {
		out.Thinking = over.Thinking
	}
	if over.WebSearch != nil {
		out.WebSearch = over.WebSearch
	}
	if over.MaxOutputTokens != nil {
		out.MaxOutputTokens = over.MaxOutputTokens
	}
	if over.MaxContinuations != nil {
		out.MaxContinuations = over.MaxContinuations
	}
	if over.ProgressReviewAfterTools != nil {
		out.ProgressReviewAfterTools = over.ProgressReviewAfterTools
	}
	if over.EvidenceReviewMinTools != nil {
		out.EvidenceReviewMinTools = over.EvidenceReviewMinTools
	}
	if over.ToolTimeoutSecs != nil {
		out.ToolTimeoutSecs = over.ToolTimeoutSecs
	}
	if over.Learning.Mode != "" {
		out.Learning.Mode = over.Learning.Mode
	}
	if over.Learning.TaskReview != nil {
		out.Learning.TaskReview = over.Learning.TaskReview
	}
	if over.Learning.ReviewChanges != nil {
		out.Learning.ReviewChanges = over.Learning.ReviewChanges
	}
	if over.Learning.Feedback != nil {
		out.Learning.Feedback = over.Learning.Feedback
	}
	if over.Learning.Auto != nil {
		out.Learning.Auto = over.Learning.Auto
	}
	if over.Learning.MaxCases != nil {
		out.Learning.MaxCases = over.Learning.MaxCases
	}
	if over.Learning.AutoMaxRequests != nil {
		out.Learning.AutoMaxRequests = over.Learning.AutoMaxRequests
	}
	if over.Learning.OrganizeEvery != nil {
		out.Learning.OrganizeEvery = over.Learning.OrganizeEvery
	}
	if over.Learning.MinTools != nil {
		out.Learning.MinTools = over.Learning.MinTools
	}
	if over.Learning.RetryMaxOutputTokens != nil {
		out.Learning.RetryMaxOutputTokens = over.Learning.RetryMaxOutputTokens
	}
	if over.Learning.MaxOutputTokens != nil {
		out.Learning.MaxOutputTokens = over.Learning.MaxOutputTokens
	}
	if over.Guard.MaxSteps != nil {
		out.Guard.MaxSteps = over.Guard.MaxSteps
	}
	if over.Guard.BudgetStop != nil {
		out.Guard.BudgetStop = over.Guard.BudgetStop
	}
	if over.Guard.MaxWeightedBudget != nil {
		out.Guard.MaxWeightedBudget = over.Guard.MaxWeightedBudget
	}
	if over.Guard.MaxRepeatCalls != nil {
		out.Guard.MaxRepeatCalls = over.Guard.MaxRepeatCalls
	}
	if over.OutputGuard.MaxLines != nil {
		out.OutputGuard.MaxLines = over.OutputGuard.MaxLines
	}
	if over.OutputGuard.MaxBytes != nil {
		out.OutputGuard.MaxBytes = over.OutputGuard.MaxBytes
	}
	if over.OutputGuard.HeadLines != nil {
		out.OutputGuard.HeadLines = over.OutputGuard.HeadLines
	}
	if over.OutputGuard.TailLines != nil {
		out.OutputGuard.TailLines = over.OutputGuard.TailLines
	}
	if over.OutputGuard.HeadBytes != nil {
		out.OutputGuard.HeadBytes = over.OutputGuard.HeadBytes
	}
	if over.OutputGuard.TailBytes != nil {
		out.OutputGuard.TailBytes = over.OutputGuard.TailBytes
	}
	if over.Compaction.ModelWindows != nil {
		out.Compaction.ModelWindows = over.Compaction.ModelWindows
	}
	if over.Compaction.MaxContextTokens != nil {
		out.Compaction.MaxContextTokens = over.Compaction.MaxContextTokens
	}
	if over.Compaction.TriggerRatio != nil {
		out.Compaction.TriggerRatio = over.Compaction.TriggerRatio
	}
	if over.Compaction.KeepRecentMessages != nil {
		out.Compaction.KeepRecentMessages = over.Compaction.KeepRecentMessages
	}
	return out
}

// readFileWithFallback reads dir/name from disk; an absent file falls back to
// the embedded copy. A file that exists but cannot be read is an error.
func readFileWithFallback(dir, name string) (string, error) {
	full := filepath.Join(dir, name)
	data, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Fall back to embedded.
			embedded, embErr := fs.ReadFile(harnessfs.DefaultFS, name)
			if embErr != nil {
				return "", fmt.Errorf("embedded fallback for %q: %w", name, embErr)
			}
			return string(embedded), nil
		}
		return "", fmt.Errorf("read %q: %w", full, err)
	}
	return string(data), nil
}

// parseConfig decodes and validates config.json content. Unknown fields,
// trailing content, and out-of-range values are all rejected.
func parseConfig(raw string) (Config, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()

	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse error: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Config{}, fmt.Errorf("unexpected trailing JSON content")
	}
	if err := validateConfig(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func validateConfig(cfg Config) error {
	if cfg.SchemaVersion != 1 {
		return fmt.Errorf("unsupported schema_version %d (supported: 1)", cfg.SchemaVersion)
	}
	if cfg.Provider != "" {
		kind, model, hasModel := strings.Cut(cfg.Provider, ":")
		if hasModel && strings.TrimSpace(model) == "" {
			return fmt.Errorf("empty model in provider spec")
		}
		switch kind {
		case "chat", "openai_chat", "responses", "response", "openai_responses", "claude", "anthropic", "gemini":
		default:
			return fmt.Errorf("invalid provider %q", kind)
		}
	}
	switch cfg.Thinking {
	case "", "off", "auto", "low", "medium", "high":
		// OK
	default:
		return fmt.Errorf("invalid thinking %q (must be off|auto|low|medium|high)", cfg.Thinking)
	}
	if m := cfg.Learning.Mode; m != "" && m != "context" && m != "independent" {
		return fmt.Errorf("learning.mode must be context or independent")
	}
	if n := cfg.Learning.MaxCases; n != nil && *n < 0 {
		return fmt.Errorf("learning.max_cases must be non-negative")
	}
	if n := cfg.Learning.AutoMaxRequests; n != nil && *n < 1 {
		return fmt.Errorf("learning.auto_max_requests must be positive")
	}
	for model, limit := range cfg.Compaction.ModelWindows {
		if strings.TrimSpace(model) == "" || limit < 1 {
			return fmt.Errorf("compaction.model_windows requires named models and positive token limits")
		}
	}
	if n := cfg.Learning.OrganizeEvery; n != nil && *n < 0 {
		return fmt.Errorf("learning.organize_every must be non-negative")
	}
	if n := cfg.Learning.MinTools; n != nil && *n < 1 {
		return fmt.Errorf("learning.min_tools must be positive")
	}
	if n := cfg.Learning.RetryMaxOutputTokens; n != nil && (*n < 0 || *n > MaxOutputTokens) {
		return fmt.Errorf("learning.retry_max_output_tokens out of range")
	}
	if n := cfg.Learning.MaxOutputTokens; n != nil && (*n < 1 || *n > MaxOutputTokens) {
		return fmt.Errorf("learning.max_output_tokens out of range")
	}
	if cfg.Compaction.MaxContextTokens != nil && *cfg.Compaction.MaxContextTokens < 0 {
		return fmt.Errorf("compaction.max_context_tokens must be >= 0")
	}
	if cfg.Compaction.TriggerRatio != nil {
		r := *cfg.Compaction.TriggerRatio
		if r <= 0 || r >= 1 {
			return fmt.Errorf("compaction.trigger_ratio %.4f is out of range (0,1)", r)
		}
	}
	if cfg.Compaction.KeepRecentMessages != nil && *cfg.Compaction.KeepRecentMessages <= 0 {
		return fmt.Errorf("compaction.keep_recent_messages must be > 0")
	}
	if cfg.Guard.MaxSteps != nil && *cfg.Guard.MaxSteps <= 0 {
		return fmt.Errorf("guard.max_steps must be > 0")
	}
	if cfg.Guard.MaxWeightedBudget != nil && *cfg.Guard.MaxWeightedBudget <= 0 {
		return fmt.Errorf("guard.max_weighted_budget must be > 0")
	}
	if cfg.Guard.MaxRepeatCalls != nil && *cfg.Guard.MaxRepeatCalls <= 0 {
		return fmt.Errorf("guard.max_repeat_calls must be > 0")
	}
	if cfg.OutputGuard.MaxLines != nil && *cfg.OutputGuard.MaxLines <= 0 {
		return fmt.Errorf("output_guard.max_lines must be > 0")
	}
	if cfg.OutputGuard.MaxBytes != nil && *cfg.OutputGuard.MaxBytes <= 0 {
		return fmt.Errorf("output_guard.max_bytes must be > 0")
	}
	if cfg.OutputGuard.HeadLines != nil && *cfg.OutputGuard.HeadLines <= 0 {
		return fmt.Errorf("output_guard.head_lines must be > 0")
	}
	if cfg.OutputGuard.TailLines != nil && *cfg.OutputGuard.TailLines <= 0 {
		return fmt.Errorf("output_guard.tail_lines must be > 0")
	}
	if cfg.OutputGuard.HeadBytes != nil && *cfg.OutputGuard.HeadBytes <= 0 {
		return fmt.Errorf("output_guard.head_bytes must be > 0")
	}
	if cfg.OutputGuard.TailBytes != nil && *cfg.OutputGuard.TailBytes <= 0 {
		return fmt.Errorf("output_guard.tail_bytes must be > 0")
	}
	if n := cfg.ProgressReviewAfterTools; n != nil && *n < 0 {
		return fmt.Errorf("progress_review_after_tools must be non-negative")
	}
	if n := cfg.EvidenceReviewMinTools; n != nil && *n < 0 {
		return fmt.Errorf("evidence_review_min_tools must be non-negative")
	}
	if cfg.ToolTimeoutSecs != nil && *cfg.ToolTimeoutSecs <= 0 {
		return fmt.Errorf("tool_timeout_seconds must be > 0")
	}
	if cfg.MaxOutputTokens != nil && *cfg.MaxOutputTokens < 0 {
		return fmt.Errorf("max_output_tokens must be >= 0")
	}
	if cfg.MaxContinuations != nil && *cfg.MaxContinuations < 0 {
		return fmt.Errorf("max_continuations must be >= 0")
	}
	return nil
}

func computeFingerprint(h *Harness) string {
	// Canonical form: sorted-key JSON of Config + system prompt.
	cfgBytes, _ := json.Marshal(h.Config)
	sum := sha256.Sum256(append(cfgBytes, []byte(h.SystemPrompt)...))
	return fmt.Sprintf("%x", sum[:4]) // 8 hex chars
}
