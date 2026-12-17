// Command rsi provides the offline evaluation, fixture-verification, baseline,
// and noise-calibration CLI for pagent's Dual-Flywheel RSI system (docs/RSI_DESIGN.md).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

func main() {
	if err := runCLI(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "rsi: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return fmt.Errorf("missing subcommand (want: smoke | eval | baseline | calibrate)")
	}
	switch args[0] {
	case "smoke":
		return runSmoke(args[1:], stdout)
	case "eval":
		return runEvalCmd(ctx, args[1:], stdout, false)
	case "baseline":
		return runEvalCmd(ctx, args[1:], stdout, true)
	case "calibrate":
		return runCalibrate(args[1:], stdout)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: rsi <smoke|eval|baseline|calibrate> [flags]")
	fmt.Fprintln(w, "  smoke      Validate task specs, harness load, and frozen fixture hashes (0 LLM tokens)")
	fmt.Fprintln(w, "  eval       Run concurrent headless evaluation and write traces + trials.jsonl + summary.json")
	fmt.Fprintln(w, "  baseline   Run eval, write baseline.json + calibration.json, and record fixture hashes")
	fmt.Fprintln(w, "  calibrate  Compute within-task trial bootstrap delta from a trials.jsonl file")
}

func runSmoke(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("smoke", flag.ContinueOnError)
	tasksDir := fs.String("tasks", "eval/tasks", "directory containing *.json task definitions")
	baseDir := fs.String("base-dir", "", "optional base directory for resolving relative fixture_dir paths")
	harnessDir := fs.String("harness", "", "optional harness directory overriding embedded defaults")
	assertFrozen := fs.Bool("assert-fixture-unchanged", false, "require every task with fixture_dir to declare a matching fixture_hash")
	if err := fs.Parse(args); err != nil {
		return err
	}

	h, err := loadHarness(*harnessDir)
	if err != nil {
		return err
	}
	tasks, err := rsi.LoadTasks(*tasksDir)
	if err != nil {
		return err
	}
	checks, err := rsi.VerifyFixtures(tasks, *baseDir, *assertFrozen)
	if err != nil {
		return err
	}

	report := struct {
		HarnessSource      string             `json:"harness_source"`
		HarnessFingerprint string             `json:"harness_fingerprint"`
		Tasks              int                `json:"tasks"`
		AssertFrozen       bool               `json:"assert_fixture_unchanged"`
		Fixtures           []rsi.FixtureCheck `json:"fixtures"`
	}{
		HarnessSource:      h.Source,
		HarnessFingerprint: h.Fingerprint,
		Tasks:              len(tasks),
		AssertFrozen:       *assertFrozen,
		Fixtures:           checks,
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func runEvalCmd(ctx context.Context, args []string, stdout io.Writer, isBaseline bool) error {
	name := "eval"
	if isBaseline {
		name = "baseline"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	tasksDir := fs.String("tasks", "eval/tasks", "directory containing *.json task definitions")
	baseDir := fs.String("base-dir", "", "optional base directory for resolving relative fixture_dir paths")
	outDir := fs.String("out", "", "output directory (defaults to runs/eval/<timestamp>)")
	harnessDir := fs.String("harness", "", "optional harness directory overriding embedded defaults")
	envPath := fs.String("env", ".env", "path to .env file")
	policySpec := fs.String("policy", "auto", "policy provider spec (e.g. auto, chat:deepseek-flash, claude:claude-sonnet-5-5)")
	k := fs.Int("k", 3, "trials per task")
	concurrency := fs.Int("concurrency", 4, "max concurrent trials")
	tempFlag := fs.Float64("temperature", -1, "explicit sampling temperature (>=0); <0 uses provider default")
	thinking := fs.String("thinking", "auto", "thinking level: off|auto|low|medium|high")
	maxSteps := fs.Int("max-steps", 50, "hard eval cap on max model steps per trial")
	budget := fs.Float64("budget", 1_000_000, "hard eval cap on weighted token budget per trial")
	maxRepeat := fs.Int("max-repeat", 4, "hard eval cap on identical repeated tool calls per trial")
	maxTokens := fs.Int("max-tokens", 0, "optional max output tokens per model call")
	z := fs.Float64("z", rsi.DefaultCalibrateZ, "calibration z-score multiplier (baseline only)")
	resamples := fs.Int("resamples", rsi.DefaultCalibrateResamples, "bootstrap resamples (baseline only)")
	seed := fs.Int64("seed", rsi.DefaultCalibrateSeed, "deterministic RNG seed (baseline only)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	h, err := loadHarness(*harnessDir)
	if err != nil {
		return err
	}
	tasks, err := rsi.LoadTasks(*tasksDir)
	if err != nil {
		return err
	}
	checks, err := rsi.VerifyFixtures(tasks, *baseDir, false)
	if err != nil {
		return err
	}

	if strings.TrimSpace(*outDir) == "" {
		tag := time.Now().UTC().Format("20060102-150405")
		if isBaseline {
			*outDir = filepath.Join("runs", "default", "baseline-"+tag)
		} else {
			*outDir = filepath.Join("runs", "default", "eval-"+tag)
		}
	}

	_ = provider.LoadEnvFile(*envPath)
	if home, hErr := os.UserHomeDir(); hErr == nil {
		_ = provider.LoadEnvFile(filepath.Join(home, ".config", "pagent", ".env"))
	}
	envCfg := provider.ReadEnvConfig()
	var tempPtr *float64
	if *tempFlag >= 0 {
		v := *tempFlag
		tempPtr = &v
	}

	spec := strings.TrimSpace(*policySpec)
	if spec == "" {
		spec = "auto"
	}
	providerFactory := func(callCtx context.Context) (provider.Provider, error) {
		return provider.NewFromSpec(callCtx, spec, envCfg)
	}

	commit := currentGitHead()
	trials, err := rsi.RunEval(ctx, rsi.RunConfig{
		Tasks:           tasks,
		BaseDir:         *baseDir,
		OutDir:          *outDir,
		TrialsPerTask:   *k,
		Concurrency:     *concurrency,
		Harness:         h,
		HarnessCommit:   commit,
		ProviderFactory: providerFactory,
		Temperature:     tempPtr,
		ThinkingLevel:   provider.ThinkingLevel(strings.ToLower(strings.TrimSpace(*thinking))),
		MaxSteps:        *maxSteps,
		Budget:          *budget,
		MaxRepeat:       *maxRepeat,
		MaxOutputTokens: *maxTokens,
	})
	if err != nil {
		return err
	}

	trialsPath := filepath.Join(*outDir, "trials.jsonl")
	if err := rsi.WriteTrialsJSONL(trialsPath, trials); err != nil {
		return err
	}
	summary := rsi.Summarize(trials)
	summaryPath := filepath.Join(*outDir, "summary.json")
	if err := writeJSONFile(summaryPath, summary); err != nil {
		return err
	}

	if isBaseline {
		cal, calErr := rsi.Calibrate(trials, *z, *resamples, *seed)
		if calErr != nil {
			return calErr
		}
		if err := writeJSONFile(filepath.Join(*outDir, "calibration.json"), cal); err != nil {
			return err
		}
		baselineDoc := struct {
			CreatedAt          string                `json:"created_at"`
			HarnessCommit      string                `json:"harness_commit,omitempty"`
			HarnessFingerprint string                `json:"harness_fingerprint"`
			Fixtures           []rsi.FixtureCheck    `json:"fixtures"`
			Summary            rsi.EvalSummary       `json:"summary"`
			Calibration        rsi.CalibrationResult `json:"calibration"`
		}{
			CreatedAt:          time.Now().UTC().Format(time.RFC3339),
			HarnessCommit:      commit,
			HarnessFingerprint: h.Fingerprint,
			Fixtures:           checks,
			Summary:            summary,
			Calibration:        cal,
		}
		if err := writeJSONFile(filepath.Join(*outDir, "baseline.json"), baselineDoc); err != nil {
			return err
		}
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"out_dir":             *outDir,
		"trials_path":         trialsPath,
		"summary_path":        summaryPath,
		"harness_fingerprint": h.Fingerprint,
		"summary":             summary,
	})
}

func runCalibrate(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("calibrate", flag.ContinueOnError)
	inPath := fs.String("in", "", "path to trials.jsonl")
	outPath := fs.String("out", "", "optional path to write calibration.json")
	z := fs.Float64("z", rsi.DefaultCalibrateZ, "z-score multiplier (default 1.8)")
	resamples := fs.Int("resamples", rsi.DefaultCalibrateResamples, "bootstrap resamples (default 2000)")
	seed := fs.Int64("seed", rsi.DefaultCalibrateSeed, "deterministic RNG seed (default 42)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*inPath) == "" {
		return fmt.Errorf("calibrate requires -in <trials.jsonl>")
	}
	trials, err := rsi.ReadTrialsJSONL(*inPath)
	if err != nil {
		return err
	}
	cal, err := rsi.Calibrate(trials, *z, *resamples, *seed)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*outPath) != "" {
		if err := writeJSONFile(*outPath, cal); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(cal)
}

func loadHarness(harnessDir string) (*harness.Harness, error) {
	if strings.TrimSpace(harnessDir) != "" {
		return harness.LoadDir(harnessDir, true)
	}
	return harness.LoadEmbedded()
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

func currentGitHead() string {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
