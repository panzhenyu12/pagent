package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/experience"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

func numbers(text string) ([]int, error) {
	var out []int
	if text != "" {
		for s := range strings.SplitSeq(text, ",") {
			n, err := strconv.Atoi(s)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("expected comma-separated positive IDs")
			}
			out = append(out, n)
		}
	}
	return out, nil
}

func runExperience(ctx context.Context, args []string, out, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("expected observe, draft, export, verify, enable, disable, rollback or show")
	}
	fs := flag.NewFlagSet("experience "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("file", "", "private journal (0600)")
	e := experience.Event{Action: args[0]}
	var from, parents, dir, config string
	switch e.Action {
	case "observe":
		e.Observation = new(experience.Observation)
		fs.StringVar(&e.Observation.Source, "source", "", "source task ID or local case label")
		fs.StringVar(&e.Observation.Note, "note", "", "sanitized failure or recovery")
	case "draft":
		e.Draft = new(experience.Draft)
		fs.BoolVar(&e.Draft.CheckPages, "check-pages", false, "also join read artifact pages for outcome checks")
		fs.BoolVar(&e.Draft.CheckOutcomes, "check-outcomes", false, "check scoped command results and latest outcomes without format checks")
		fs.BoolVar(&e.Draft.CheckFilters, "check-filters", false, "also check explicit eligibility before grouping (requires -check-contract)")
		fs.BoolVar(&e.Draft.CheckContract, "check-contract", false, "also check output and coverage constraints")
		fs.StringVar(&from, "from", "", "observation IDs")
		fs.StringVar(&parents, "parents", "", "previous versions to revise or merge")
		fs.StringVar(&e.Draft.Scope, "scope", "", "intended scope")
		fs.StringVar(&e.Draft.Exception, "except", "", "counterexample or exclusion")
		fs.StringVar(&e.Draft.Rule, "rule", "", "one line of guidance")
	case "show":
	case "export", "verify", "enable", "disable", "rollback":
		fs.IntVar(&e.Version, "version", 0, "explicit revision number")
		if e.Action == "enable" || e.Action == "rollback" {
			fs.BoolVar(&e.Confirm, "confirm", false, "confirm this revision for use")
		}
		if e.Action == "verify" {
			fs.StringVar(&dir, "run", "", "independent natural self-review directory")
			fs.StringVar(&config, "config", "rsi.json", "evaluation settings")
		}
	default:
		return fmt.Errorf("unknown experience operation")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *file == "" || fs.NArg() != 0 {
		return fmt.Errorf("expected -file and named options")
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	var err error
	switch e.Action {
	case "draft":
		e.Draft.Observations, err = numbers(from)
		if err != nil {
			return err
		}
		e.Draft.Parents, err = numbers(parents)
		if err != nil {
			return err
		}
	case "export", "show":
		s, err := experience.Journal(*file, nil)
		if err != nil {
			return err
		}
		if e.Action == "show" {
			return enc.Encode(s)
		}
		if e.Version <= 0 || e.Version > len(s.Versions) {
			return fmt.Errorf("unknown version")
		}
		v := s.Versions[e.Version-1]
		rule := map[string]any{"name": "conflict", "rule": v.Rule, "on_demand": true, "conflicts_only": true}
		if v.CheckPages {
			rule["check_pages"] = true
		}
		if v.CheckOutcomes {
			rule["check_outcomes"] = true
		}
		if v.CheckFilters {
			rule["check_filters"] = true
		}
		if v.CheckContract {
			rule["check_contract"] = true
		}
		return enc.Encode([]map[string]any{{"name": "generic", "rule": ""}, rule})
	case "verify":
		if dir == "" {
			return fmt.Errorf("expected -run")
		}
		opt, err := rsi.LoadOptions(config)
		if err != nil {
			return err
		}
		e.Evidence, err = rsi.ValidateExperience(ctx, opt, dir)
		if err != nil {
			return err
		}
	}
	s, err := experience.Journal(*file, &e)
	if err != nil {
		return err
	}
	if e.Action == "observe" {
		return enc.Encode(map[string]int{"observation": len(s.Observations)})
	}
	if e.Action == "draft" {
		e.Version = len(s.Versions)
	}
	return enc.Encode(s.Versions[e.Version-1])
}
