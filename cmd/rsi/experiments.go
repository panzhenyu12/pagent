package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/panzhenyu12/pagent/internal/rsi"
)

func runExperiment(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		args = []string{"help"}
	}
	switch args[0] {
	case "-h", "--help", "help":
		w := stdout
		fmt.Fprintln(w, "Usage: rsi exp <command> [flags]")
		fmt.Fprintln(w, "  vibe-solve     Run one benchmark turn with a JSON command bridge to the evaluator")
		fmt.Fprintln(w, "  stream-batch   Run a bounded text-only batch for the continuous evaluation driver")
		fmt.Fprintln(w, "  dev-check   Compare development drafts and repairs on isolated Go tasks")
		fmt.Fprintln(w, "  check-final  Audit deterministic repairs and page costs offline")
		fmt.Fprintln(w, "  confirm-review  Retest paired on-demand reviews and audit both blocks (uses model)")
		fmt.Fprintln(w, "  confirm     Retest a frozen prompt twice and audit eligible blocks (uses model)")
		fmt.Fprintln(w, "  experience  Local journal: observe, draft, export, verify, enable, disable, rollback, show")
		fmt.Fprintln(w, "  self-review Compare single-rule checks on identical drafts (uses model)")
		fmt.Fprintln(w, "  skill-pair Compare two preloaded skill bodies on diagnostics in both orders (uses model)")

		return nil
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

	default:
		return fmt.Errorf("unknown experiment %q (see rsi exp help)", args[0])
	}
}
