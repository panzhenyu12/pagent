package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestOptInReviewOneBounceReadOnlyAndTurnScope(t *testing.T) {
	reg := tool.NewRegistry()
	writes := 0
	if err := reg.Register(tool.ToolDef{Name: "change", Description: "test write", RiskLevel: tool.RiskSideEffect, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(context.Context, json.RawMessage) (string, error) {
		writes++
		return "ok", nil
	}}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(tool.NewReadFileTool(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	call := func(id string) provider.TurnResponse {
		return provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{Name: "change", ID: id, Arguments: json.RawMessage("{}")}}}
	}
	answer := func(text string) provider.TurnResponse {
		return provider.TurnResponse{Text: text, StopReason: provider.StopEndTurn}
	}
	p := newMockProvider("test", "offline", answer("draft"), call("forbidden"), answer("fixed"), call("allowed"), answer("next"), answer("confirmed"))
	note := ReviewPrompt("Check the evidence.")
	s, err := NewSession(SessionConfig{Provider: p, Registry: reg, ApprovalMode: ModeYOLO, SelfReviewPrompt: note})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.RunTurn(context.Background(), "inspect")
	if err != nil || first.Answer != "fixed" || writes != 0 || first.Steps != 3 {
		t.Fatal(first, err, writes)
	}
	if len(p.requests[0].Tools) != 2 || len(p.requests[1].Tools) != 1 || p.requests[1].Tools[0].Name != "read_file" || p.requests[1].Messages[2].Content != note {
		t.Fatal("wrong exposure")
	}
	last := p.requests[2].Messages
	if !last[len(last)-1].ToolResults[0].IsError {
		t.Fatal("side effect not blocked")
	}
	second, err := s.RunTurn(context.Background(), "apply")
	if err != nil || second.Answer != "confirmed" || writes != 1 || len(p.requests[3].Tools) != 2 || s.ApprovalMode() != ModeYOLO {
		t.Fatal("turn leaked review permissions", second, err, writes)
	}
	if _, err := NewSession(SessionConfig{Provider: p, SelfReviewPrompt: strings.Repeat("x", 4097)}); err == nil {
		t.Fatal("oversized note")
	}
}

func TestReviewRespectsTruncationAndBudget(t *testing.T) {
	for _, stop := range []provider.StopReason{provider.StopMaxTokens, provider.StopEndTurn} {
		p := newMockProvider("test", "offline", provider.TurnResponse{Text: "draft", StopReason: stop})
		cfg := SessionConfig{Provider: p, SelfReviewPrompt: ReviewPrompt(""), MaxContinuations: -1}
		if stop == provider.StopEndTurn {
			cfg.GuardConfig.MaxSteps = 1
		}
		s, err := NewSession(cfg)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.RunTurn(context.Background(), "query")
		s.Close()
		if err != nil || res.Steps != 1 || res.Answer != "draft" {
			t.Fatal(res, err)
		}
	}
}
