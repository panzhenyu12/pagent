// Command replay runs the current CLI decision on draft prefixes only.
// It does not receive task IDs, fixture paths, grades or review outcomes.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type prefix struct {
	Prompt   string             `json:"prompt"`
	Draft    string             `json:"draft"`
	Messages []provider.Message `json:"messages"`
}

func run() error {
	var rows []prefix
	input := json.NewDecoder(os.Stdin)
	input.DisallowUnknownFields()
	if err := input.Decode(&rows); err != nil {
		return err
	}
	decisions := make([][]string, len(rows))
	for i, row := range rows {
		decisions[i] = agent.ReviewReasons(row.Prompt, row.Draft, row.Messages)
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Rule      string     `json:"rule"`
		Decisions [][]string `json:"decisions"`
	}{agent.EvidenceRule, decisions})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
