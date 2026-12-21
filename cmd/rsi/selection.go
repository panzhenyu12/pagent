package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/panzhenyu12/pagent/internal/rsi"
)

func runSelection(name string, args []string, w io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	history := fs.String("history", "", "local JSONL decision log for a frozen task set")
	total := fs.Int("rounds", 12, "planned rounds for edit scheduling")
	var inc, cand, split, base, head, root, id, problem, hypothesis, predicted string
	var diagnostic bool
	if name == "readjudicate" {
		fs.StringVar(&split, "split", "", "training suite for reconciliation replay (default: round manifest)")
		fs.StringVar(&inc, "incumbent", "", "control trials.jsonl")
		fs.StringVar(&cand, "candidate", "", "candidate trials.jsonl")
		fs.BoolVar(&diagnostic, "diagnostic", false, "non-selectable replay or transfer audit")
		fs.StringVar(&base, "base", "", "trusted base commit for change attribution")
		fs.StringVar(&head, "head", "", "candidate commit for change attribution")
		fs.StringVar(&root, "root", ".", "Git repository")
		fs.StringVar(&id, "record", "", "unique edit ID to append to -history")
		fs.StringVar(&problem, "problem", "", "problem cluster")
		fs.StringVar(&hypothesis, "hypothesis", "", "brief non-sensitive hypothesis")
		fs.StringVar(&predicted, "predict", "", "comma-separated task IDs")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *total < 1 {
		return fmt.Errorf("expected flags and positive -rounds")
	}
	var log []rsi.Entry
	if *history != "" {
		var err error
		log, err = rsi.History(*history)
		if err != nil && !(id != "" && os.IsNotExist(err)) {
			return err
		}
	}
	if name == "lessons" {
		if *history == "" {
			return fmt.Errorf("expected -history")
		}
		notes, err := rsi.Lessons(log)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, notes)
		return err
	}
	next := rsi.NextRound(log, *total)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if name == "status" {
		return enc.Encode(next)
	}
	if inc == "" || cand == "" || (base == "") != (head == "") || id != "" && *history == "" {
		return fmt.Errorf("expected -incumbent and -candidate, pair -base with -head and -record with -history")
	}
	a, err := rsi.ReadTrialsJSONL(inc)
	if err != nil {
		return err
	}
	b, err := rsi.ReadTrialsJSONL(cand)
	if err != nil {
		return err
	}
	opt := rsi.SelectionOptions{Diagnostic: diagnostic, History: log, BestScore: next.BestScore}
	if base != "" {
		opt.Changes, err = rsi.InspectCandidate(root, base, head)
		if err != nil {
			return err
		}
		for _, arm := range []struct {
			trials []rsi.TrialResult
			rev    string
		}{{a, opt.Changes.Base}, {b, opt.Changes.Head}} {
			for _, t := range arm.trials {
				if len(t.HarnessCommit) < 7 || !strings.HasPrefix(arm.rev, t.HarnessCommit) {
					return fmt.Errorf("trial commit does not match inspected tree")
				}
			}
		}
	}
	suite, control := rsi.Evidence(a)
	tasks := rsi.TaskSet(a)
	for i := len(log) - 1; i >= 0; i-- {
		if log[i].Diagnostic || log[i].Decision.Comparison.Invalid {
			continue
		}
		if log[i].Suite != suite {
			opt.BestScore = 0
		}
		break
	}
	d, err := rsi.Select(a, b, opt)
	if err != nil {
		return err
	}
	if err := rsi.ReplayReview(context.Background(), root, split, cand, opt.Changes, a, b, &d); err != nil {
		return err
	}

	if !d.Diagnostic {
		for _, old := range log {
			if old.Diagnostic || old.Decision.Comparison.Invalid {
				continue
			}
			if old.TaskSet != "" && old.TaskSet != tasks || old.TaskSet == "" && old.Suite != suite && old.Model == b[0].PolicyModel {
				return fmt.Errorf("use a separate decision log for each frozen task set")
			}
			if next.Refresh && old.Control == control {
				return fmt.Errorf("refresh incumbent after three rounds before reusing this log")
			}
		}
	}
	e := rsi.Entry{ID: id, TaskSet: tasks, Suite: suite, Control: control, Problem: problem, Hypothesis: hypothesis, Model: b[0].PolicyModel, Commit: b[0].HarnessCommit, Diagnostic: d.Diagnostic, Changes: opt.Changes, Decision: d}
	if predicted != "" {
		e.Predicted = strings.Split(predicted, ",")
	}
	e = rsi.Attribute(e)
	if id != "" {
		if !d.Diagnostic && next.Budget == 0 {
			return fmt.Errorf("round limit reached")
		}
		if err := rsi.Record(*history, e, len(log)); err != nil {
			return err
		}
	}
	return enc.Encode(e)
}
