package gatetests

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type policy struct {
	answers  []provider.TurnResponse
	requests []provider.TurnRequest
}

func (*policy) Name() string  { return "stub" }
func (*policy) Model() string { return "local" }
func (p *policy) Complete(_ context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	p.requests = append(p.requests, req)
	return p.answers[len(p.requests)-1], nil
}
func text(s string) provider.TurnResponse {
	return provider.TurnResponse{StopReason: provider.StopEndTurn, Text: s}
}
func calls(names ...string) provider.TurnResponse {
	r := provider.TurnResponse{StopReason: provider.StopToolUse}
	for i, n := range names {
		r.ToolCalls = append(r.ToolCalls, provider.ToolCall{ID: string(rune('a' + i)), Name: n, Arguments: json.RawMessage(`{}`)})
	}
	return r
}
func session(t *testing.T, cfg agent.SessionConfig) (*agent.Session, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trace.jsonl")
	log, err := agent.OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Store = log
	s, err := agent.NewSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

type review struct{ hooks.NoopPipeline }

func (review) BeforeModelCall(_ context.Context, v hooks.ModelCallView) hooks.ModelCallAdvice {
	if v.TurnStart {
		return hooks.ModelCallAdvice{AppendUserNotes: "check evidence"}
	}
	return hooks.ModelCallAdvice{}
}
func (review) BeforeComplete(context.Context, hooks.CompleteView) hooks.CompleteAdvice {
	return hooks.CompleteAdvice{BouncePrompt: "verify"}
}
func TestBoundedReviewPreservesPrefixAndTrace(t *testing.T) {
	p := &policy{answers: []provider.TurnResponse{text("a"), text("b"), text("c")}}
	reg := tool.NewRegistry()
	if err := reg.Register(tool.NewReadFileTool(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	s, path := session(t, agent.SessionConfig{Provider: p, Registry: reg, SystemPrompt: "stable", Pipeline: review{}, MaxContinuations: -1})
	r, err := s.RunTurn(context.Background(), "user")
	if err != nil || r.Answer != "c" || r.Steps != 3 {
		t.Fatal(r, err)
	}
	for i, q := range p.requests {
		if q.SystemPrompt != "stable" || !reflect.DeepEqual(q.Tools, reg.Specs()) || len(q.Messages) != 2+i*2 || q.Messages[0].Content != "user" {
			t.Fatal("unstable prefix", q)
		}
	}
	events, err := agent.LoadAllSessionEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range events {
		if ev.Origin == agent.OriginHook && ev.Message != nil {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("hook origins %d", n)
	}
	var stats agent.TraceStats
	stats.AddSession(events)
	if stats.Turns != 1 || stats.Steps != 3 {
		t.Fatal(stats)
	}
}
