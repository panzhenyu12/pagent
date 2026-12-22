package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

func runEvolution(ctx context.Context, cmd string, args []string, out, progress io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(progress)
	var opt rsi.EvolutionOptions
	var config string
	fs.StringVar(&opt.Domain, "domain", "", "experiment name in runs/ (required)")
	fs.IntVar(&opt.Round, "round", 1, "one-based round to start or resume")
	if cmd == "run" {
		fs.StringVar(&config, "config", "rsi.json", "experiment configuration")
		fs.StringVar(&opt.Mentor, "mentor", "", "mentor provider:model or policy")
		fs.StringVar(&opt.Policy, "policy", "", "policy provider:model")
		fs.StringVar(&opt.Thinking, "thinking", "", "policy thinking level")
		fs.StringVar(&opt.Split, "split", "", "training suite directory under eval/")
		fs.StringVar(&opt.HeldoutSplit, "heldout-split", "", "separate diagnostic suite under eval/")
		fs.BoolVar(&opt.Engineering, "engineering", false, "allow trusted writable or workspace-graded training tasks")
		fs.BoolVar(&opt.HeldoutEngineering, "heldout-engineering", false, "allow trusted engineering audits")
		fs.StringVar(&opt.Hook, "hook", "", "target a registered experiment: "+rsi.HookNames())
		fs.StringVar(&opt.Skill, "skill", "", "revise a harness skill or create one from an evaluator seed")
		fs.StringVar(&opt.TransferSplit, "transfer-split", "", "independent diagnostic suite under eval/ in the evaluator revision")
		fs.StringVar(&opt.Experience, "experience", "", "portable experience notes for the mentor")
		fs.StringVar(&opt.Features, "features", "", "domain feature lexicon")
		fs.IntVar(&opt.K, "k", 0, "trials per task")
		fs.IntVar(&opt.Rounds, "rounds", 0, "total plan length")
		fs.IntVar(&opt.Limit, "round-budget", 0, "weighted limit for the entire round")
		fs.IntVar(&opt.Concurrency, "concurrency", 0, "parallel policy trials")
		fs.IntVar(&opt.MaxSteps, "max-steps", 0, "model steps per task")
		fs.IntVar(&opt.MaxRepeat, "max-repeat", 0, "repeated tool calls per task")
		fs.IntVar(&opt.MaxTokens, "max-tokens", 0, "output tokens per call")
		fs.Float64Var(&opt.TaskBudget, "task-budget", 0, "weighted limit per task")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || opt.Domain == "" {
		return fmt.Errorf("expected -domain and flags")
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if cmd == "heldout" {
		a, err := rsi.Heldout(opt.Domain, opt.Round)
		if err != nil {
			return err
		}
		return enc.Encode(a)
	}
	// Load a complete profile first, then reapply only explicit flags.
	settings, err := rsi.LoadOptions(config)
	if err != nil {
		return err
	}
	var overrides []struct{ name, value string }
	fs.Visit(func(f *flag.Flag) {
		overrides = append(overrides, struct{ name, value string }{f.Name, f.Value.String()})
	})
	opt = settings
	opt.Round = 1
	for _, v := range overrides {
		if err = fs.Set(v.name, v.value); err != nil {
			return err
		}
	}
	if err := resolveExecution(&opt); err != nil {
		return err
	}
	m, err := provider.NewFromSpec(ctx, opt.Mentor, provider.ReadEnvConfig())
	if err != nil {
		return err
	}
	result, err := rsi.RunEvolution(ctx, opt, m, progress)
	if err != nil {
		return err
	}
	return enc.Encode(result)
}

func resolveExecution(opt *rsi.EvolutionOptions) error {
	if err := provider.LoadEnvFile(".env"); err != nil {
		return err
	}
	if home, err := os.UserHomeDir(); err == nil {
		_ = provider.LoadEnvFile(filepath.Join(home, ".config/pagent/.env"))
	}
	opt.ResolveModels(provider.ReadEnvConfig())
	return nil
}

func runSkillPair(ctx context.Context, args []string, out, progress io.Writer) error {
	fs := flag.NewFlagSet("skill-pair", flag.ContinueOnError)
	fs.SetOutput(progress)
	var pair rsi.SkillPair
	config := fs.String("config", "rsi.json", "experiment profile, k trials per task in each order")
	fs.StringVar(&pair.Control, "control", "", "control SKILL.md")
	fs.StringVar(&pair.Candidate, "candidate", "", "candidate SKILL.md with identical metadata")
	fs.StringVar(&pair.Prompt, "prompt", "", "optional frozen common system prompt")
	fs.StringVar(&pair.Out, "out", "", "dedicated diagnostic output directory")
	splits := fs.String("splits", "", "comma-separated read-only diagnostic suites under eval/")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *splits == "" || pair.Control == "" || pair.Candidate == "" || pair.Out == "" {
		return fmt.Errorf("expected -control, -candidate, -splits and -out")
	}
	pair.Splits = strings.Split(*splits, ",")
	opt, err := rsi.LoadOptions(*config)
	if err != nil {
		return err
	}
	if err = resolveExecution(&opt); err != nil {
		return err
	}
	result, err := pair.Run(ctx, opt, progress)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func runSelfReview(ctx context.Context, args []string, out, progress io.Writer) error {
	fs := flag.NewFlagSet("self-review", flag.ContinueOnError)
	fs.SetOutput(progress)
	config := fs.String("config", "rsi.json", "experiment profile")
	rules := fs.String("rules", "", "review checks JSON with a generic control first")
	source := fs.String("omit-from", "", "controlled diagnostic only: reuse one correct draft batch with one list item omitted per answer")
	probes := fs.String("probes", "", "controlled diagnostic only: scripted read-only actions and synthetic drafts for the on-demand check")
	allProbes := fs.Bool("probe-all", false, "evaluate every configured review on each scripted draft (uses model for every arm)")
	splits := fs.String("splits", "", "comma-separated read-only diagnostic suites under eval/")
	dir := fs.String("out", "", "dedicated output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *splits == "" || *rules == "" || *dir == "" {
		return fmt.Errorf("expected -rules, -splits and -out")
	}
	o, err := rsi.LoadOptions(*config)
	if err != nil {
		return err
	}
	if err = resolveExecution(&o); err != nil {
		return err
	}
	result, err := rsi.RunSelfReview(ctx, o, *rules, strings.Split(*splits, ","), *dir, *source, *probes, *allProbes, progress)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
