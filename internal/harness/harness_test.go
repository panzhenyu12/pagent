package harness_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness"
)

// ── Embedded defaults ─────────────────────────────────────────────────────────

func TestLoadEmbedded_Succeeds(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	if !strings.Contains(h.SystemPrompt, "pagent") {
		t.Errorf("system prompt missing expected content")
	}
	if h.Config.SchemaVersion != 1 {
		t.Errorf("schema_version want 1, got %d", h.Config.SchemaVersion)
	}
	if h.Source != "embedded" {
		t.Errorf("source want 'embedded', got %q", h.Source)
	}
	if len(h.Fingerprint) != 8 {
		t.Errorf("fingerprint want 8 chars, got %d: %q", len(h.Fingerprint), h.Fingerprint)
	}
}

func TestLoadEmbedded_Defaults(t *testing.T) {
	h, _ := harness.LoadEmbedded()
	cfg := h.Config
	if cfg.Provider != "responses:deepseek-flash" || cfg.Thinking != "high" {
		t.Fatalf("defaults: %s %s", cfg.Provider, cfg.Thinking)
	}
	// Guard defaults
	if cfg.Guard.MaxWeightedBudget == nil || *cfg.Guard.MaxWeightedBudget != 5_000_000 {
		t.Errorf("guard.max_weighted_budget want 5000000")
	}
	if cfg.Guard.MaxSteps == nil || *cfg.Guard.MaxSteps != 150 {
		t.Errorf("guard.max_steps want 150")
	}
	if cfg.Guard.MaxRepeatCalls == nil || *cfg.Guard.MaxRepeatCalls != 4 {
		t.Errorf("guard.max_repeat_calls want 4")
	}
	// Compaction
	if cfg.Compaction.KeepRecentMessages == nil || *cfg.Compaction.KeepRecentMessages != 8 {
		t.Errorf("compaction.keep_recent_messages want 8")
	}
	// Tool timeout
	if cfg.ToolTimeoutSecs == nil || *cfg.ToolTimeoutSecs != 30 {
		t.Errorf("tool_timeout_seconds want 30")
	}
	// Output guard
	if cfg.OutputGuard.MaxLines == nil || *cfg.OutputGuard.MaxLines != 120 {
		t.Errorf("output_guard.max_lines want 120")
	}
}

// ── Fingerprint stability ─────────────────────────────────────────────────────

func TestFingerprint_Stable(t *testing.T) {
	h1, _ := harness.LoadEmbedded()
	h2, _ := harness.LoadEmbedded()
	if h1.Fingerprint != h2.Fingerprint {
		t.Errorf("fingerprint not stable: %q != %q", h1.Fingerprint, h2.Fingerprint)
	}
}

func TestFingerprint_ChangesWithContent(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "system_prompt.md", "Different prompt.\n")
	writeFile(t, dir, "config.json", validConfigJSON(1, 50, 5_000_000, 4))

	h1, _ := harness.LoadEmbedded()
	h2, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if h1.Fingerprint == h2.Fingerprint {
		t.Errorf("fingerprint should differ when system_prompt changes")
	}
}

// ── External full override ────────────────────────────────────────────────────

func TestLoadDir_FullOverride(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "system_prompt.md", "Custom prompt.\n")
	writeFile(t, dir, "config.json", validConfigJSON(1, 99, 9_000_000, 3))

	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !strings.Contains(h.SystemPrompt, "Custom prompt") {
		t.Errorf("system prompt not overridden")
	}
	if h.Config.Guard.MaxSteps == nil || *h.Config.Guard.MaxSteps != 99 {
		t.Errorf("guard.max_steps not overridden")
	}
	if filepath.IsAbs(h.Source) == false {
		t.Errorf("Source should be absolute path, got %q", h.Source)
	}
}

// ── Partial override (only system_prompt) ─────────────────────────────────────

func TestLoadDir_PartialOverride_PromptOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "system_prompt.md", "Only prompt.\n")
	// config.json absent → falls back to embedded

	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !strings.Contains(h.SystemPrompt, "Only prompt") {
		t.Errorf("system prompt not overridden")
	}
	// Config should be embedded defaults.
	if h.Config.SchemaVersion != 1 {
		t.Errorf("config not from embedded fallback")
	}
}

func TestLoadDir_PartialOverride_ConfigOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", validConfigJSON(1, 77, 2_000_000, 2))
	// system_prompt.md absent → falls back to embedded

	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !strings.Contains(h.SystemPrompt, "pagent") {
		t.Errorf("system prompt not from embedded fallback")
	}
	if h.Config.Guard.MaxSteps == nil || *h.Config.Guard.MaxSteps != 77 {
		t.Errorf("config.guard.max_steps not overridden")
	}
}

// ── Fail-Closed: explicit non-existent path ───────────────────────────────────

func TestLoadDir_ExplicitMissing_FailClosed(t *testing.T) {
	_, err := harness.LoadDir("/nonexistent/path/harness", true)
	if err == nil {
		t.Fatal("expected error for missing explicit directory, got nil")
	}
}

func TestResolve_ExplicitMissing_FailClosed(t *testing.T) {
	t.Setenv("PAGENT_HARNESS_DIR", "/no/such/dir")
	_, err := harness.Resolve(os.Getenv("PAGENT_HARNESS_DIR"))
	if err == nil {
		t.Fatal("expected fail-closed error for missing PAGENT_HARNESS_DIR")
	}
}

// ── Unknown fields rejected ───────────────────────────────────────────────────

func TestLoadDir_UnknownField_Rejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"unknown_field":"bad"}`)

	_, err := harness.LoadDir(dir, true)
	if err == nil {
		t.Fatal("expected error for unknown JSON field, got nil")
	}
}

// ── Invalid parameter values ──────────────────────────────────────────────────

func TestLoadDir_BadSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":99}`)
	_, err := harness.LoadDir(dir, true)
	if err == nil {
		t.Fatal("expected error for unsupported schema_version")
	}
}

func TestLoadDir_BadThinking(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"thinking":"turbo"}`)
	_, err := harness.LoadDir(dir, true)
	if err == nil {
		t.Fatal("expected error for invalid thinking value")
	}
}

func TestLoadDir_BadTriggerRatio(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"compaction":{"trigger_ratio":1.5}}`)
	_, err := harness.LoadDir(dir, true)
	if err == nil {
		t.Fatal("expected error for trigger_ratio out of (0,1)")
	}
}

func TestLoadDir_NegativeGuardSteps(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"guard":{"max_steps":-1}}`)
	_, err := harness.LoadDir(dir, true)
	if err == nil {
		t.Fatal("expected error for negative max_steps")
	}
}

func TestLoadDir_InvalidOutputGuardAndCompaction(t *testing.T) {
	cases := []struct {
		name string
		json string
	}{
		{"output_guard.max_lines=0", `{"schema_version":1,"output_guard":{"max_lines":0}}`},
		{"output_guard.head_bytes<0", `{"schema_version":1,"output_guard":{"head_bytes":-5}}`},
		{"compaction.keep_recent=0", `{"schema_version":1,"compaction":{"keep_recent_messages":0}}`},
		{"compaction.max_ctx<0", `{"schema_version":1,"compaction":{"max_context_tokens":-10}}`},
		{"trailing_json_garbage", `{"schema_version":1} {"extra":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "config.json", tc.json)
			if _, err := harness.LoadDir(dir, true); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadDir_EmptyPromptRejectedExplicitly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "system_prompt.md", "   \n\t\n")
	if _, err := harness.LoadDir(dir, true); err == nil {
		t.Fatal("expected error for empty explicit system_prompt.md")
	}
}

func TestLoadDir_PartialConfigMergesEmbeddedDefaults(t *testing.T) {
	emb, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	dir := t.TempDir()
	// Only specify schema_version + thinking="high" (matches embedded default)
	writeFile(t, dir, "config.json", `{"schema_version":1,"thinking":"high"}`)

	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if h.Config.Guard.MaxSteps == nil || *h.Config.Guard.MaxSteps != 150 {
		t.Fatalf("expected merged embedded guard.max_steps=150, got %v", h.Config.Guard.MaxSteps)
	}
	if h.Config.Compaction.KeepRecentMessages == nil || *h.Config.Compaction.KeepRecentMessages != 8 {
		t.Fatalf("expected merged embedded keep_recent_messages=8, got %v", h.Config.Compaction.KeepRecentMessages)
	}
	if h.Fingerprint != emb.Fingerprint {
		t.Errorf("canonical fingerprint should match embedded when partial config matches defaults: got %q want %q", h.Fingerprint, emb.Fingerprint)
	}
}

// ── Auto-detected directory: absent is fine, broken is not ────────────────────

func TestResolve_NoExplicit_UsesEmbedded(t *testing.T) {
	// Point home to a temp dir with no harness subdirectory.
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	h, err := harness.Resolve("")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if h.Source != "embedded" {
		t.Errorf("expected embedded source, got %q", h.Source)
	}
}

func TestLoadDir_NonExplicitMissingDir_UsesEmbedded(t *testing.T) {
	h, err := harness.LoadDir(filepath.Join(t.TempDir(), "does-not-exist"), false)
	if err != nil {
		t.Fatalf("absent auto-detected directory should fall back to embedded, got %v", err)
	}
	if h.Source != "embedded" {
		t.Errorf("expected embedded source, got %q", h.Source)
	}
}

func TestLoadDir_NonExplicitEmptyDir_FallsBackPerFile(t *testing.T) {
	emb, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	// Directory exists but holds neither file: both fall back, nothing errors.
	h, err := harness.LoadDir(t.TempDir(), false)
	if err != nil {
		t.Fatalf("empty directory should fall back per file, got %v", err)
	}
	if h.Fingerprint != emb.Fingerprint {
		t.Errorf("fingerprint want %q (embedded), got %q", emb.Fingerprint, h.Fingerprint)
	}
}

// A harness file the user owns but got wrong must never be swallowed: tuning a
// config that silently never loaded is worse than a loud startup failure.
func TestLoadDir_NonExplicitBrokenFile_FailsClosed(t *testing.T) {
	cases := []struct {
		name string
		file string
		body string
	}{
		{"malformed_json", "config.json", `{"schema_version":1,`},
		{"unknown_field", "config.json", `{"schema_version":1,"bogus":1}`},
		{"invalid_value", "config.json", `{"schema_version":1,"thinking":"turbo"}`},
		{"unsupported_schema", "config.json", `{"schema_version":2}`},
		{"empty_prompt", "system_prompt.md", "   \n\t\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, tc.file, tc.body)
			if _, err := harness.LoadDir(dir, false); err == nil {
				t.Fatalf("expected error for broken %s in auto-detected dir, got nil", tc.file)
			}
		})
	}
}

func TestResolve_HomeDirBrokenConfig_FailsClosed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	harnessHome := filepath.Join(home, ".config", "pagent", "harness")
	if err := os.MkdirAll(harnessHome, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFile(t, harnessHome, "config.json", `{"schema_version":1,"guard":{"max_steps":-1}}`)

	if _, err := harness.Resolve(""); err == nil {
		t.Fatal("expected Resolve to fail on broken ~/.config/pagent/harness/config.json, got nil")
	}
}

// 回归：~/.config/pagent/harness 若被误建成普通文件，属于「存在但坏了」，
// 必须报错而不是当成不存在静默回退内嵌默认。
func TestLoadDir_PathIsRegularFile_FailsClosed(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		file := filepath.Join(t.TempDir(), "harness")
		writeFile(t, filepath.Dir(file), filepath.Base(file), `{"schema_version":1}`)

		if _, err := harness.LoadDir(file, explicit); err == nil {
			t.Fatalf("explicit=%v: expected error when harness path is a regular file, got nil", explicit)
		}
	}
}

func TestResolve_HomeDirHarnessIsRegularFile_FailsClosed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".config", "pagent"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFile(t, filepath.Join(home, ".config", "pagent"), "harness", `{"schema_version":1}`)

	if _, err := harness.Resolve(""); err == nil {
		t.Fatal("expected Resolve to fail when ~/.config/pagent/harness is a regular file, got nil")
	}
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func validConfigJSON(schemaVersion, maxSteps int, budget float64, maxRepeat int) string {
	return fmt.Sprintf(
		`{"schema_version":%d,"guard":{"max_steps":%d,"max_weighted_budget":%g,"max_repeat_calls":%d}}`,
		schemaVersion, maxSteps, budget, maxRepeat,
	)
}

func TestLearningOverrides(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"learning":{"auto":false,"mode":"independent","min_tools":3}}`)
	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	l := h.Config.Learning
	if l.Auto == nil || *l.Auto || l.Mode != "independent" || *l.MinTools != 3 || l.MaxOutputTokens == nil || *l.MaxOutputTokens != 32768 || l.RetryMaxOutputTokens == nil || *l.RetryMaxOutputTokens != 65536 {
		t.Fatal(l)
	}
	writeFile(t, dir, "config.json", `{"schema_version":1,"learning":{"retry_max_output_tokens":0}}`)
	if h, err := harness.LoadDir(dir, true); err != nil || *h.Config.Learning.RetryMaxOutputTokens != 0 {
		t.Fatal("cannot disable retry", err)
	}
	for _, bad := range []string{`"mode":"unknown"`, `"min_tools":0`, `"max_output_tokens":-1`, `"retry_max_output_tokens":-1`, `"retry_max_output_tokens":9999999`} {
		writeFile(t, dir, "config.json", `{"schema_version":1,"learning":{`+bad+`}}`)
		if _, err = harness.LoadDir(dir, true); err == nil {
			t.Fatal("invalid learning config accepted", bad)
		}
	}
}

func TestLearningAndBudgetOverrides(t *testing.T) {
	defaults, err := harness.LoadEmbedded()
	if err != nil || defaults.Config.Learning.ReviewChanges == nil || !*defaults.Config.Learning.ReviewChanges || defaults.Config.Learning.TaskReview == nil || !*defaults.Config.Learning.TaskReview {
		t.Fatal("review disabled by default", err)
	}
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"guard":{"budget_stop":true},"learning":{"review_changes":false,"task_review":false,"max_cases":0,"organize_every":2}}`)
	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	cfg := h.Config
	if *cfg.Learning.ReviewChanges || *cfg.Learning.TaskReview || !*cfg.Guard.BudgetStop || *cfg.Learning.MaxCases != 0 || *cfg.Learning.OrganizeEvery != 2 {
		t.Fatal("overrides lost")
	}
	for _, field := range []string{"max_cases", "organize_every"} {
		writeFile(t, dir, "config.json", fmt.Sprintf(`{"schema_version":1,"learning":{"%s":-1}}`, field))
		if _, err := harness.LoadDir(dir, true); err == nil {
			t.Fatal(field)
		}
	}
}

func TestEvidenceReviewOverrides(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []int{0, 9, -1} {
		writeFile(t, dir, "config.json", fmt.Sprintf(`{"schema_version":1,"evidence_review_min_tools":%d}`, n))
		h, err := harness.LoadDir(dir, true)
		if n < 0 {
			if err == nil {
				t.Fatal("negative threshold")
			}
			continue
		}
		if err != nil || *h.Config.EvidenceReviewMinTools != n {
			t.Fatal(n, err)
		}
	}
}

func TestEmbeddedPromptHasNoTrialInstructions(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"INDEX.md", "full key", "group by", "retry-origin", "replay-series", "CSV"} {
		if strings.Contains(h.SystemPrompt, term) {
			t.Errorf("trial instruction in default prompt: %q", term)
		}
	}
}

func TestWindowAndReviewLimits(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil || *h.Config.Learning.AutoMaxRequests != 6 || *h.Config.Learning.OrganizeEvery != 0 || *h.Config.Guard.BudgetStop {
		t.Fatal("unexpected defaults", err)
	}
	dir := t.TempDir()
	writeFile(t, dir, "config.json", `{"schema_version":1,"learning":{"auto_max_requests":4},"compaction":{"model_windows":{"custom":1024}}}`)
	h, err = harness.LoadDir(dir, true)
	if err != nil || *h.Config.Learning.AutoMaxRequests != 4 || h.Config.Compaction.ModelWindows["custom"] != 1024 || *h.Config.Compaction.TriggerRatio != 0.7 {
		t.Fatal("lost config", err)
	}
	for _, invalid := range []string{`"learning":{"auto_max_requests":0}`, `"compaction":{"model_windows":{"test":-1}}`, `"compaction":{"model_windows":{" ":100}}`} {
		writeFile(t, dir, "config.json", `{"schema_version":1,`+invalid+"}")
		if _, err := harness.LoadDir(dir, true); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestProgressReviewOverrides(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []int{0, 3, -1} {
		writeFile(t, dir, "config.json", fmt.Sprintf(`{"schema_version":1,"progress_review_after_tools":%d}`, n))
		h, err := harness.LoadDir(dir, true)
		if n < 0 {
			if err == nil {
				t.Fatal("negative threshold")
			}
			continue
		}
		if err != nil || *h.Config.ProgressReviewAfterTools != n {
			t.Fatal(n, err)
		}
	}
}
