package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// A controlled prefix is always synthetic, never billed or written as a
// sampled model response in the trial ledger. Only the review goes live.
type reviewProbe struct {
	Calls [][]json.RawMessage `json:"calls"`
	Draft string              `json:"draft"`
}

func (p reviewProbe) complete(req provider.TurnRequest) (provider.TurnResponse, error) {
	switch len(req.Messages) {
	case 1:
		if len(p.Calls) == 0 || strings.TrimSpace(p.Draft) == "" {
			return provider.TurnResponse{}, fmt.Errorf("missing probe actions or draft")
		}
		resp := provider.TurnResponse{StopReason: provider.StopToolUse}
		for i, action := range p.Calls {
			var name string
			if len(action) != 2 || json.Unmarshal(action[0], &name) != nil || (name != "read_file" && name != "rg_search") {
				return provider.TurnResponse{}, fmt.Errorf("probe actions must be file reads or searches")
			}
			resp.ToolCalls = append(resp.ToolCalls, provider.ToolCall{ID: fmt.Sprintf("probe%d", i), Name: name, Arguments: action[1]})
		}
		return resp, nil
	case 3:
		results := req.Messages[2].ToolResults
		if len(results) != len(p.Calls) {
			break
		}
		for _, r := range results {
			if r.IsError {
				return provider.TurnResponse{}, fmt.Errorf("probe tool failed")
			}
		}
		return provider.TurnResponse{Text: p.Draft, StopReason: provider.StopEndTurn}, nil
	}
	return provider.TurnResponse{}, fmt.Errorf("unexpected probe boundary")
}

// Rebuild the zero-usage prefix on resume. checkRevision compares every
// message and every step with the prefix recorded in the paid review.
func scriptedDrafts(ctx context.Context, cfg RunConfig, dir string, raw []byte) ([]TrialResult, error) {
	var specs map[string]*reviewProbe
	if err := strictJSON(raw, &specs); err != nil {
		return nil, err
	}
	if len(specs) != len(cfg.Tasks) {
		return nil, fmt.Errorf("incomplete probe set")
	}
	cfg.reviews = map[string]*draftReplay{}
	for _, task := range cfg.Tasks {
		probe := specs[task.ID]
		if probe == nil || !task.ReadOnly || !task.Diagnostic || task.Grader.Command != "" {
			return nil, fmt.Errorf("expected a read-only probe for %s", task.ID)
		}
		cfg.reviews[task.ID] = &draftReplay{probe: probe}
	}
	cfg.OutDir = dir
	rows, err := RunEval(ctx, cfg)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Validity != ValidityOK || r.Grade.Error != "" || r.Usage.TotalTokens() != 0 || r.Steps != 2 || r.Answer != specs[r.TaskID].Draft {
			return nil, fmt.Errorf("invalid synthetic prefix for %s (%s)", r.TaskID, r.Validity)
		}
	}
	return rows, nil
}
