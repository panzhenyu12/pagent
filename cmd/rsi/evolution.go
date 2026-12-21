package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

func runEvolution(ctx context.Context, cmd string, args []string, out, progress io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(progress)
	var opt rsi.EvolutionOptions
	fs.StringVar(&opt.Domain, "domain", "", "experiment name in runs/ (required)")
	fs.IntVar(&opt.Round, "round", 1, "one-based round to start or resume")
	if cmd == "run" {
		fs.StringVar(&opt.Mentor, "mentor", "responses", "mentor for analysis, proposal and independent critique")
		fs.StringVar(&opt.Split, "split", "focused-v2", "frozen read-only training suite name under eval/")
		fs.StringVar(&opt.Hook, "hook", "", "run a targeted L2 experiment (grouped-totals or reconcile-totals), otherwise let the mentor choose")
		fs.IntVar(&opt.K, "k", 3, "trials per task")
		fs.IntVar(&opt.Rounds, "rounds", 12, "planned rounds for scheduling (only one is run)")
		fs.IntVar(&opt.Limit, "round-budget", 6500000, "weighted unit limit including control, mentors and optional heldout")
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
	if err := provider.LoadEnvFile(".env"); err != nil {
		return err
	}
	if home, err := os.UserHomeDir(); err == nil {
		_ = provider.LoadEnvFile(filepath.Join(home, ".config/pagent/.env"))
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
