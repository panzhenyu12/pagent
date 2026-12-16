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
// system_prompt.md, only config.json, or both; missing files fall back to
// the embedded default for that file.
package harness

import (
	"bytes"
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
	Thinking         string `json:"thinking,omitempty"`    // off|auto|low|medium|high
	WebSearch        *bool  `json:"web_search,omitempty"`
	MaxOutputTokens  *int   `json:"max_output_tokens,omitempty"`
	MaxContinuations *int   `json:"max_continuations,omitempty"`
	ToolTimeoutSecs  *int   `json:"tool_timeout_seconds,omitempty"`

	// Loop guard
	Guard GuardConfig `json:"guard,omitempty"`

	// Output guard
	OutputGuard OutputGuardConfig `json:"output_guard,omitempty"`

	// Compaction
	Compaction CompactionConfig `json:"compaction,omitempty"`
}

// GuardConfig maps to agent.LoopGuardConfig.
type GuardConfig struct {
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
	MaxContextTokens    *int     `json:"max_context_tokens,omitempty"`
	TriggerRatio        *float64 `json:"trigger_ratio,omitempty"`
	KeepRecentMessages  *int     `json:"keep_recent_messages,omitempty"`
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

// ── Loading ───────────────────────────────────────────────────────────────────

// LoadEmbedded loads only the binary-embedded defaults. Never fails unless
// the embed.FS is broken (which is a build error, not a runtime error).
func LoadEmbedded() (*Harness, error) {
	return loadFromFS(harnessfs.DefaultFS, "embedded")
}

// LoadDir loads harness files from dir, falling back to embedded defaults for
// any missing file. If explicit is true (the user provided -harness or
// PAGENT_HARNESS_DIR), the call is fail-closed: a missing directory, unreadable
// file, or invalid JSON causes an error rather than a silent fallback.
func LoadDir(dir string, explicit bool) (*Harness, error) {
	info, err := os.Stat(dir)
	if err != nil {
		if explicit {
			return nil, fmt.Errorf("harness directory %q: %w", dir, err)
		}
		// Auto-detected optional directory doesn't exist — use embedded.
		return LoadEmbedded()
	}
	if !info.IsDir() {
		if explicit {
			return nil, fmt.Errorf("harness path %q is not a directory", dir)
		}
		return LoadEmbedded()
	}

	// Read each file from the external directory; fall back to embedded when absent.
	prompt, err := readFileWithFallback(dir, "system_prompt.md", explicit)
	if err != nil {
		return nil, err
	}
	prompt = normalizePrompt(prompt)
	if prompt == "" {
		if explicit {
			return nil, fmt.Errorf("harness %q: system_prompt.md must not be empty", dir)
		}
		embedded, embErr := fs.ReadFile(harnessfs.DefaultFS, "system_prompt.md")
		if embErr != nil {
			return nil, fmt.Errorf("embedded fallback for system_prompt.md: %w", embErr)
		}
		prompt = normalizePrompt(string(embedded))
	}

	cfgBytes, err := readFileWithFallback(dir, "config.json", explicit)
	if err != nil {
		return nil, err
	}

	baseCfg, err := loadEmbeddedConfig()
	if err != nil {
		return nil, err
	}
	overrideCfg, err := parseConfig(cfgBytes, explicit)
	if err != nil {
		return nil, fmt.Errorf("harness %q: config.json: %w", dir, err)
	}
	cfg := mergeConfig(baseCfg, overrideCfg)

	abs, _ := filepath.Abs(dir)
	h := &Harness{
		SystemPrompt: prompt,
		Config:       cfg,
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

	// Auto-detect ~/.config/pagent/harness — optional, never fail-closed.
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".config", "pagent", "harness")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return LoadDir(candidate, false)
		}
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
	cfg, err := parseConfig(string(cfgBytes), true)
	if err != nil {
		return nil, fmt.Errorf("embedded harness: config.json: %w", err)
	}
	h := &Harness{
		SystemPrompt: prompt,
		Config:       cfg,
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
	return parseConfig(string(cfgBytes), true)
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
	if over.ToolTimeoutSecs != nil {
		out.ToolTimeoutSecs = over.ToolTimeoutSecs
	}
	if over.Guard.MaxSteps != nil {
		out.Guard.MaxSteps = over.Guard.MaxSteps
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

// readFileWithFallback reads path/name from disk; if absent falls back to the
// embedded copy. If explicit and the file exists but is unreadable, it errors.
func readFileWithFallback(dir, name string, explicit bool) (string, error) {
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
		if explicit {
			return "", fmt.Errorf("read %q: %w", full, err)
		}
		// Non-explicit, unreadable file → embedded fallback.
		embedded, embErr := fs.ReadFile(harnessfs.DefaultFS, name)
		if embErr != nil {
			return "", fmt.Errorf("embedded fallback for %q: %w", name, embErr)
		}
		return string(embedded), nil
	}
	return string(data), nil
}

// parseConfig decodes and validates config.json content.
// explicit controls whether unknown fields or bad values are fatal.
func parseConfig(raw string, explicit bool) (Config, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()

	var cfg Config
	decodeErr := dec.Decode(&cfg)
	if decodeErr == nil {
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			decodeErr = fmt.Errorf("unexpected trailing JSON content")
		}
	}
	if decodeErr != nil {
		if explicit {
			return Config{}, fmt.Errorf("parse error: %w", decodeErr)
		}
		// Non-explicit (auto-detected home dir): fall back to embedded on parse error.
		embedded, _ := fs.ReadFile(harnessfs.DefaultFS, "config.json")
		dec2 := json.NewDecoder(bytes.NewReader(embedded))
		dec2.DisallowUnknownFields()
		if err2 := dec2.Decode(&cfg); err2 != nil {
			return Config{}, fmt.Errorf("embedded config parse error: %w", err2)
		}
		return cfg, nil
	}

	if err := validateConfig(cfg); err != nil {
		if explicit {
			return Config{}, err
		}
		return loadEmbeddedConfig()
	}
	return cfg, nil
}

func validateConfig(cfg Config) error {
	if cfg.SchemaVersion != 1 {
		return fmt.Errorf("unsupported schema_version %d (supported: 1)", cfg.SchemaVersion)
	}
	switch cfg.Thinking {
	case "", "off", "auto", "low", "medium", "high":
		// OK
	default:
		return fmt.Errorf("invalid thinking %q (must be off|auto|low|medium|high)", cfg.Thinking)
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
