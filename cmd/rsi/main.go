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

	"github.com/panzhenyu12/pagent/internal/agent"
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
		return fmt.Errorf("missing subcommand")
	}
	switch args[0] {
	case "export":
		return runExport(ctx, args[1:], stdout, stderr)
	case "vibe-solve":
		return runVibe(ctx, args[1:], os.Stdin, stdout)
	case "stream-batch":
		return runStreamBatch(ctx, args[1:], os.Stdin, stdout)
	case "dev-check":
		fs := flag.NewFlagSet("dev-check", flag.ContinueOnError)
		fs.SetOutput(stderr)
		name := fs.String("name", "", "developer run")
		compactOnly := fs.Bool("compact-control", false, "sample the scripted starts with compact evidence only")
		generic := fs.Bool("generic-control", false, "sample the scripted starts with a generic repair prompt only")
		config := fs.String("config", "rsi.json", "experiment profile")
		verify := fs.Bool("verify-only", false, "regrade saved traces without model calls")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *name == "" {
			return fmt.Errorf("expected dev-check -name RUN")
		}
		var o rsi.EvolutionOptions
		if !*verify {
			var err error
			if o, err = rsi.LoadOptions(*config); err != nil {
				return err
			}
			if err = resolveExecution(&o); err != nil {
				return err
			}
		}
		result, err := rsi.RunDevCheck(ctx, o, *name, *verify, *generic, *compactOnly, stderr)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "check-final":
		fs := flag.NewFlagSet("check-final", flag.ContinueOnError)
		fs.SetOutput(stderr)
		name := fs.String("name", "", "frozen confirm-review run")
		train := fs.Bool("training-only", false, "omit both held-out suites from the postcheck")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *name == "" {
			return fmt.Errorf("expected check-final -name RUN")
		}
		result, err := rsi.CheckFinal(ctx, *name, *train)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "confirm-review":
		fs := flag.NewFlagSet("confirm-review", flag.ContinueOnError)
		fs.SetOutput(stderr)
		config := fs.String("config", "rsi.json", "experiment profile")
		name := fs.String("name", "", "frozen review run under runs/confirm-review")
		locatedOnly := fs.Bool("located-only", false, "collect just draft (prior) and located review for offline checks, no promotion")
		rules := fs.String("rules", "", "frozen generic, prior and located rules")
		train := fs.String("train", "", "fresh non-diagnostic outcome suite")
		audit := fs.String("audit", "", "independent outcome holdout in addition to the configured holdout")
		verify := fs.Bool("verify-only", false, "verify the saved run offline")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("expected named options")
		}
		var opt rsi.EvolutionOptions
		if !*verify {
			var err error
			opt, err = rsi.LoadOptions(*config)
			if err != nil {
				return err
			}
			if err = resolveExecution(&opt); err != nil {
				return err
			}
		} else if *rules != "" || *train != "" || *audit != "" || *locatedOnly {
			return fmt.Errorf("verify uses the frozen plan")
		}
		result, err := rsi.ConfirmReview(ctx, opt, *name, *rules, *train, *audit, *verify, *locatedOnly, stderr)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "confirm":
		fs := flag.NewFlagSet("confirm", flag.ContinueOnError)
		fs.SetOutput(stderr)
		config := fs.String("config", "rsi.json", "experiment configuration")
		verify := fs.Bool("verify-only", false, "verify local receipts and traces with no model calls")
		base := fs.String("base", "", "trusted base commit")
		head := fs.String("head", "", "frozen prompt candidate commit")
		name := fs.String("name", "", "confirmation name under runs/confirm")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("expected named options")
		}
		if *verify {
			if *base != "" || *head != "" {
				return fmt.Errorf("verify uses the frozen manifest")
			}
			result, err := rsi.VerifyConfirmation(ctx, *name)
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(result)
		}
		opt, err := rsi.LoadOptions(*config)
		if err != nil {
			return err
		}
		if err = resolveExecution(&opt); err != nil {
			return err
		}
		result, err := rsi.Confirm(ctx, opt, *base, *head, *name, stderr)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "experience":
		return runExperience(ctx, args[1:], stdout, stderr)
	case "self-review":
		return runSelfReview(ctx, args[1:], stdout, stderr)
	case "skill-pair":
		return runSkillPair(ctx, args[1:], stdout, stderr)
	case "run", "heldout":
		return runEvolution(ctx, args[0], args[1:], stdout, stderr)
	case "lint":
		fs := flag.NewFlagSet("lint", flag.ContinueOnError)
		root := fs.String("root", ".", "pagent repository root")
		base := fs.String("base", "", "trusted Git revision, also check frozen files and paths")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("usage: rsi lint [-root dir] [-base revision]")
		}
		issues, err := rsi.Lint(*root, *base)
		if err != nil {
			return err
		}
		if err := json.NewEncoder(stdout).Encode(map[string]any{"base_checked": *base != "", "issues": issues, "ok": len(issues) == 0}); err != nil {
			return err
		}
		if len(issues) > 0 {
			return fmt.Errorf("lint rejected %d issue(s)", len(issues))
		}
		return nil
	case "analyze":
		return runAnalyze(args[1:], stdout)
	case "smoke":
		return runSmoke(args[1:], stdout)
	case "eval", "baseline", "reevaluate":
		return runEvalCmd(ctx, args[1:], stdout, args[0])
	case "readjudicate", "status", "lessons":
		return runSelection(args[0], args[1:], stdout)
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
	fmt.Fprintln(w, "Usage: rsi <export|run|confirm|confirm-review|vibe-solve|stream-batch|dev-check|check-final|skill-pair|self-review|experience|heldout|analyze|lint|smoke|eval|baseline|calibrate|readjudicate|status|lessons|reevaluate> [flags]")
	fmt.Fprintln(w, "  vibe-solve     Run one benchmark turn with a JSON command bridge to the evaluator")
	fmt.Fprintln(w, "  stream-batch   Run a bounded text-only batch for the continuous evaluation driver")
	fmt.Fprintln(w, "  dev-check   Compare development drafts and repairs on isolated Go tasks")
	fmt.Fprintln(w, "  check-final  Audit deterministic repairs and page costs offline")
	fmt.Fprintln(w, "  confirm-review  Retest paired on-demand reviews and audit both blocks (uses model)")
	fmt.Fprintln(w, "  confirm     Retest a frozen prompt twice and audit eligible blocks (uses model)")
	fmt.Fprintln(w, "  experience  Local journal: observe, draft, export, verify, enable, disable, rollback, show")
	fmt.Fprintln(w, "  self-review Compare single-rule checks on identical drafts (uses model)")
	fmt.Fprintln(w, "  skill-pair Compare two preloaded skill bodies on diagnostics in both orders (uses model)")
	fmt.Fprintln(w, "  run        Run or resume one isolated evolution round (uses models)")
	fmt.Fprintln(w, "  heldout    Show sealed audit totals for a screened candidate")
	fmt.Fprintln(w, "  readjudicate  Score paired trial files offline, optionally record a decision")
	fmt.Fprintln(w, "  lessons       Export reviewed procedures and training verdicts from -history")
	fmt.Fprintln(w, "  status        Show local selection history and next-round budget")
	fmt.Fprintln(w, "  reevaluate    Retry infrastructure failures only (uses model, new output directory)")
	fmt.Fprintln(w, "  lint       Check hook AST and, with -base, frozen paths against a trusted Git revision")
	fmt.Fprintln(w, "  analyze    Summarize local traces without displaying message content (0 LLM tokens)")
	fmt.Fprintln(w, "  smoke      Validate task specs, harness load, and frozen fixture hashes (0 LLM tokens)")
	fmt.Fprintln(w, "  eval       Run concurrent headless evaluation and write traces + trials.jsonl + summary.json")
	fmt.Fprintln(w, "  baseline   Run eval, write baseline.json + calibration.json, and record fixture hashes")
	fmt.Fprintln(w, "  calibrate  Compute within-task trial bootstrap delta from a trials.jsonl file")
}

func runAnalyze(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	piDir := fs.String("pi-dir", "", "explicit Pi JSONL directory (separate, aggregate-only report)")
	root := fs.String("root", ".", "workspace whose automatic sessions to analyze")
	all := fs.Bool("all-workspaces", false, "aggregate automatic pagent logs across local workspaces")
	in := fs.String("in", "", "single session JSONL instead of workspace sessions")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: rsi analyze [-root workspace | -all-workspaces | -in session.jsonl | -pi-dir dir]")
	}
	if fs.NFlag() > 1 {
		return fmt.Errorf("choose one session source")
	}
	if *piDir != "" {
		stats, err := rsi.AnalyzePi(*piDir)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(stats)
	}
	var paths []string
	if *in != "" {
		info, err := os.Stat(*in)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected a session JSONL file")
		}
		paths = []string{*in}
	} else {
		dir, err := agent.SessionsDir(*root)
		if err != nil {
			return err
		}
		dirs := []string{dir}
		if *all {
			dirs, err = agent.WorkspaceSessionDirs()
			if err != nil {
				return err
			}
		}
		for _, folder := range dirs {
			logs, err := agent.ListSessions(folder)
			if err != nil {
				return err
			}
			for _, log := range logs {
				paths = append(paths, filepath.Join(folder, log.ID+".jsonl"))
			}
		}
	}
	var stats agent.TraceStats
	for _, path := range paths {
		events, err := agent.LoadAllSessionEvents(path)
		if err != nil {
			return fmt.Errorf("cannot read session %q: %w", path, err)
		}
		stats.AddSession(events)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(stats)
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

func runEvalCmd(ctx context.Context, args []string, stdout io.Writer, name string) error {
	isBaseline := name == "baseline"
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	var prior string
	if name == "reevaluate" {
		fs.StringVar(&prior, "in", "", "original trials.jsonl, identical tasks and flags required")
	}
	tasksDir := fs.String("tasks", "eval/tasks", "directory containing *.json task definitions")
	baseDir := fs.String("base-dir", "", "optional base directory for resolving relative fixture_dir paths")
	outDir := fs.String("out", "", "output directory (defaults to runs/eval/<timestamp>)")
	harnessDir := fs.String("harness", "", "optional harness directory overriding embedded defaults")
	calculator := fs.Bool("calculator", false, "project the approved calculator onto a read-only evaluation")
	envOnly := fs.Bool("env-only", false, "use only the supplied process environment")
	envPath := fs.String("env", ".env", "path to .env file")
	policySpec := fs.String("policy", "auto", "policy provider spec (auto or provider:model)")
	k := fs.Int("k", 3, "trials per task")
	concurrency := fs.Int("concurrency", 4, "max concurrent trials")
	tempFlag := fs.Float64("temperature", -1, "explicit sampling temperature (>=0); <0 uses provider default")
	thinking := fs.String("thinking", "", "thinking level (default from harness): off|auto|low|medium|high")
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
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	var retry []rsi.TrialResult
	if name == "reevaluate" {
		if prior == "" || *outDir == "" {
			return fmt.Errorf("reevaluate requires -in and a new -out")
		}
		retry, err = rsi.ReadTrialsJSONL(prior)
		if err != nil {
			return err
		}
		if len(retry) == 0 {
			return fmt.Errorf("empty retry input")
		}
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

	if !*envOnly {
		_ = provider.LoadEnvFile(*envPath)
		if home, hErr := os.UserHomeDir(); hErr == nil {
			_ = provider.LoadEnvFile(filepath.Join(home, ".config", "pagent", ".env"))
		}
	}
	envCfg := provider.ReadEnvConfig()
	var tempPtr *float64
	if *tempFlag >= 0 {
		v := *tempFlag
		tempPtr = &v
	}

	spec := strings.TrimSpace(*policySpec)
	if spec == "" || spec == "auto" {
		spec = h.Config.Provider
	}
	if *thinking == "" {
		*thinking = h.Config.Thinking
	}
	providerFactory := func(callCtx context.Context) (provider.Provider, error) {
		return provider.NewFromSpec(callCtx, spec, envCfg)
	}

	if _, err := os.Lstat(filepath.Join(*outDir, "trials.jsonl")); !os.IsNotExist(err) {
		return fmt.Errorf("use a fresh output directory")
	}
	p, err := providerFactory(ctx)
	if err != nil {
		return err
	}
	commit := currentGitHead()
	trials, err := rsi.RunEval(ctx, rsi.RunConfig{
		Retry: retry, Calculator: *calculator,
		PolicyProvider:  p.Name(),
		PolicyModel:     p.Model(),
		Tasks:           tasks,
		BaseDir:         *baseDir,
		OutDir:          *outDir,
		SkillRoot:       *harnessDir,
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
