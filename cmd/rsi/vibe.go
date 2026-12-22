package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// The worker has no local shell tools. Only the evaluator owns the disposable
// checkout. One request and reply at a time, including parallel tool calls.
func vibeTool(in *json.Decoder, out *json.Encoder) tool.ToolDef {
	var mu sync.Mutex
	return tool.ToolDef{Name: "shell", RiskLevel: tool.RiskSideEffect,
		Description: "Run a bash command in a fresh shell at repository root inside the offline test container. Files persist. 75 seconds per call. Output over 12000 bytes is truncated.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"],"additionalProperties":false}`),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var req struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(raw, &req) != nil || req.Command == "" || len(req.Command) > 64000 {
				return "", errors.New("invalid command")
			}
			mu.Lock()
			defer mu.Unlock()
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if err := out.Encode(req); err != nil {
				return "", err
			}
			var reply string
			err := in.Decode(&reply)
			return reply, err
		}}
}

func runVibe(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("vibe-solve", flag.ContinueOnError)
	cfg := fs.String("config", "rsi.json", "experiment profile")
	repair := fs.Bool("repair", false, "isolated repair trial with optional experimental memory")
	name := fs.String("name", "", "trial id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || !regexp.MustCompile(`^[0-9]{2}-(none|human|auto)$`).MatchString(*name) {
		return errors.New("invalid trial")
	}
	o, err := rsi.LoadOptions(*cfg)
	if err != nil {
		return err
	}
	if err = resolveExecution(&o); err != nil {
		return err
	}
	if err = o.CheckStreamLimits(ctx); err != nil {
		return err
	}
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return err
	}
	dec, enc := json.NewDecoder(io.LimitReader(in, 16<<20)), json.NewEncoder(out)
	var prompt string
	if dec.Decode(&prompt) != nil || len(prompt) == 0 || len(prompt) > 60000 {
		return errors.New("invalid prompt")
	}
	if err = enc.Encode(o); err != nil {
		return err
	}
	var ok bool
	if dec.Decode(&ok) != nil || !ok {
		return errors.New("profile not confirmed")
	}
	p, err := provider.NewFromSpec(ctx, o.Policy, provider.ReadEnvConfig())
	if err != nil {
		return err
	}
	reg := tool.NewRegistry()
	shell := vibeTool(dec, enc)
	dir := "vibe"
	var memory trialMemory
	if *repair {
		dir = "repair-loop"
		shell.Description = strings.Replace(shell.Description, "bash", "POSIX sh", 1)
		if err = reg.Register(memory.tool()); err != nil {
			return err
		}
	}
	if err = reg.Register(shell); err != nil {
		return err
	}
	store, err := agent.CreateTrialStore(filepath.Join("runs", dir, "trials", *name, "trace.jsonl"))
	if err != nil {
		return err
	}
	defer store.Close()
	s, err := agent.NewSession(agent.SessionConfig{ID: *name, Provider: p, Registry: reg, Store: store, DisableExtraTools: true,
		SystemPrompt: h.SystemPrompt, HarnessFingerprint: h.Fingerprint, ApprovalMode: agent.ModeYOLO,
		ThinkingLevel: provider.ThinkingLevel(o.Thinking), MaxOutputTokens: o.MaxTokens, MaxContinuations: -1,
		ToolTimeout: 5 * time.Minute, GuardConfig: agent.LoopGuardConfig{MaxSteps: o.MaxSteps, MaxWeightedBudget: o.TaskBudget, MaxRepeatCalls: o.MaxRepeat, Weights: provider.DefaultUsageWeights()}})
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	result, runErr := s.RunTurn(ctx, prompt)
	reply := map[string]any{"usage": s.TotalUsage(), "steps": result.Steps, "guard": result.StoppedByGuard, "failed": runErr != nil, "harness": h.Fingerprint}
	if *repair {
		reply["experience"] = memory.snapshot()
	}
	return enc.Encode(reply)
}

// Each repair trial owns its suggestions. Only the evaluator can retain them.
type trialMemory struct {
	mu    sync.Mutex
	notes []string
}

func (m *trialMemory) snapshot() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.notes...)
}

func (m *trialMemory) tool() tool.ToolDef {
	return tool.ToolDef{Name: "save_experience", RiskLevel: tool.RiskSideEffect,
		Description: "Optionally save a reusable lesson for future tasks in this experiment.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}},"required":["note"],"additionalProperties":false}`),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Note string `json:"note"`
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if json.Unmarshal(raw, &args) != nil || strings.TrimSpace(args.Note) == "" || len(args.Note) > 4096 {
				return "", errors.New("expected a nonempty note up to 4096 bytes")
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			m.notes = append(m.notes, args.Note)
			return "Recorded for this experiment.", nil
		}}
}
