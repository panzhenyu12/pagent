package main

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

// Reconstruct exactly what BeforeComplete saw, including max-token continuations.
// The offline comparison may remove a review, but must not invent a new reply.
func draftView(events []agent.SessionEvent) (hooks.CompleteView, string, error) {
	var v hooks.CompleteView
	for _, e := range events {
		if e.HookFailure != "" {
			return v, "", fmt.Errorf("hook failure")
		}
		if e.Step != nil {
			v.Step = e.Step.Step
		}
		if m := e.Message; m != nil {
			if e.Origin == agent.OriginHook {
				if e.OriginSubtype != agent.SubtypeBeforeComplete {
					return v, "", fmt.Errorf("unexpected hook")
				}
				return v, m.Content, nil
			}
			switch m.Role {
			case provider.RoleUser:
				if e.Origin == agent.OriginUser {
					v.UserInput = m.Content
				}
			case provider.RoleAssistant:
				if len(m.ToolCalls) > 0 {
					v.Answer = ""
				} else {
					v.Answer += m.Content
				}
			}
		}
		if e.Turn != nil && e.Turn.Answer == v.Answer && e.Turn.Error == "" {
			return v, "", nil
		}
	}
	return v, "", fmt.Errorf("incomplete turn")
}

func audit(folder string) error {
	trials, err := rsi.ReadTrialsJSONL(filepath.Join(folder, "trials.jsonl"))
	if err != nil {
		return err
	}
	kept, dropped := 0, 0
	for _, t := range trials {
		if t.Validity != rsi.ValidityOK || t.Truncated || t.StoppedByGuard {
			return fmt.Errorf("expected valid normal turn")
		}
		events, err := agent.LoadAllSessionEvents(t.TracePath)
		if err != nil {
			return err
		}
		v, prior, err := draftView(events)
		if err != nil {
			return err
		}
		now := hooks.NewPipeline().BeforeComplete(context.Background(), v).BouncePrompt
		switch {
		case now != "" && now != prior:
			return fmt.Errorf("new or changed review requires online evaluation")
		case now != "":
			kept++
		case prior != "":
			dropped++
			fmt.Printf("skipped %s t%d\n", t.TaskID, t.TrialIdx)
		}
	}
	fmt.Printf("trials=%d kept=%d skipped=%d unchanged_pass_through=%d\n", len(trials), kept, dropped, len(trials)-kept-dropped)
	return nil
}
