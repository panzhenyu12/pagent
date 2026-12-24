// Command replay runs the current CLI decision on draft prefixes only.
// It does not receive task IDs, fixture paths, grades or review outcomes.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

type prefix struct {
	Prompt   string             `json:"prompt"`
	Draft    string             `json:"draft"`
	Messages []provider.Message `json:"messages"`
}

func run() error {
	gate := flag.String("gate", "", "optional conflict gate: rows, contract, filtered, outcomes or outcome-pages")
	note := flag.String("review-note", "", "expand a review template from visible evidence instead of reporting triggers")
	flag.Parse()
	if *gate != "" && *gate != "rows" && *gate != "contract" && *gate != "filtered" && *gate != "outcomes" && *gate != "outcome-pages" {
		return fmt.Errorf("unsupported gate")
	}
	var rows []prefix
	input := json.NewDecoder(os.Stdin)
	input.DisallowUnknownFields()
	if err := input.Decode(&rows); err != nil {
		return err
	}
	if *note != "" {
		if *gate != "" {
			return fmt.Errorf("select either review-note or gate")
		}
		expanded := make([]string, len(rows))
		for i, row := range rows {
			expanded[i] = review.OutcomeReview(*note, row.Prompt, row.Draft, row.Messages)
		}
		return json.NewEncoder(os.Stdout).Encode(expanded)
	}
	decisions := make([][]string, len(rows))
	for i, row := range rows {
		decisions[i] = review.ReviewTriggers(*gate, row.Prompt, row.Draft, row.Messages)
	}
	if *gate != "" {
		return json.NewEncoder(os.Stdout).Encode(decisions)
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Rule      string     `json:"rule"`
		Decisions [][]string `json:"decisions"`
	}{review.EvidenceRule, decisions})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
