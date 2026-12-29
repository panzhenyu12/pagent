package agent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestMidTurnCompactionReplayAndEvidence(t *testing.T) {
	store, path := openTraceStore(t)
	a, b := observed(), observed()
	b.ToolCalls[0].ID = "second"
	b.ToolCalls[0].Arguments = []byte(`{"to":"later"}`)
	b.Usage.UncachedInput = 850
	b.ProviderMeta = &provider.ProviderMeta{ResponseID: "old-chain", ReasoningContent: "retained reasoning"}
	p := &streamingReviewProvider{mockProvider: newMockProvider("test", "selected", a, b, completeText("progress"), completeText("done"))}
	var checkpoint *LearningSnapshot
	var trace []provider.Message
	s, err := NewSession(SessionConfig{
		Provider: p, Store: store, Registry: newEchoRegistry(t, tool.RiskReadOnly), ThinkingLevel: provider.ThinkingMedium, MaxOutputTokens: 2048,
		Compaction: CompactionConfig{MaxContextTokens: 1000, KeepRecentMessages: 2},
		OnEvent: func(ev TurnEvent) {
			if ev.Checkpoint != nil {
				if len(p.requestsSeen) != 2 {
					t.Fatal("late checkpoint")
				}
				checkpoint = ev.Checkpoint
			}
		},
		CheckDraft: func(_ context.Context, _, _ string, h []provider.Message, _ int, _, _ bool) (OutcomeCheck, OriginSubtype) {
			trace = h
			return OutcomeCheck{}, ""
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	result, err := s.RunTurn(t.Context(), "keep scope")
	if err != nil || !result.Compacted || result.Answer != "done" || result.Steps != 3 || checkpoint == nil || len(checkpoint.Request.Messages) != 5 {
		t.Fatal(result, err)
	}
	summary := p.requestsSeen[2]
	if !summary.DisableToolUse || len(summary.Tools) != 0 || summary.WebSearch || summary.MaxTokens != 2048 || summary.ThinkingLevel != provider.ThinkingMedium {
		t.Fatal("summary lost runtime profile")
	}
	tail := p.requestsSeen[3].Messages
	if len(tail) != 5 || tail[2].Content != "keep scope" || tail[3].ToolCalls[0].ID != "second" || tail[4].ToolResults[0].CallID != "second" || len(trace) != 5 || trace[2].ToolResults[0].CallID != "t" || len(result.FoldedTrace) != 6 {
		t.Fatal("lost active user, pair or trajectory", tail, trace)
	}
	if m := tail[3].ProviderMeta; m == nil || m.ResponseID != "" || m.ReasoningContent != "retained reasoning" || checkpoint.Request.Messages[3].ProviderMeta.ResponseID != "old-chain" {
		t.Fatal("old chain still active or frozen snapshot mutated")
	}
	retry, err := s.RetrySnapshot(5, checkpoint.Digest())
	if err != nil || retry.Digest() != checkpoint.Digest() {
		t.Fatal("unrecoverable pre-fold checkpoint", err)
	}
	events := loadAllEvents(t, path)
	// A crash after the compaction event but before the acceleration snapshot
	// must produce the same history, origins and token totals.
	var bare []SessionEvent
	for _, e := range events {
		if e.Type != EventSnapshot {
			bare = append(bare, e)
		}
	}
	for _, log := range [][]SessionEvent{events, bare} {
		_, messages, usage, origins := replayWithOrigins(log)
		if !reflect.DeepEqual(messages, s.History()) || usage != s.TotalUsage() || latestInput(messages, origins) != 2 || origins[0] != OriginCompaction {
			t.Fatal("replay diverged", len(messages), origins, usage)
		}
	}
}

func TestWindowSwitchAndResume(t *testing.T) {
	store, path := openTraceStore(t)
	a := completeText("first")
	a.Usage.UncachedInput = 750
	cfg := SessionConfig{Store: store, Provider: newMockProvider("one", "large", a, completeText("unmetered")), Compaction: CompactionConfig{MaxContextTokens: 10000, TriggerRatio: 0.7, KeepRecentMessages: 2, ModelWindows: map[string]int{"small": 2000, "two:small": 1000}}}
	s, err := NewSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"one", "two"} {
		if _, err = s.RunTurn(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
	}
	if s.shouldAutoCompact() {
		t.Fatal("wrong model window")
	}
	p := newMockProvider("two", "small", completeText("old summary"), completeText("third"))
	if s.SwitchProvider(p) != nil || !s.shouldAutoCompact() {
		t.Fatal("provider override ignored")
	}
	s.Close()
	cfg.Store, err = OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Provider = p
	restored, err := NewSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	result, err := restored.RunTurn(t.Context(), "three")
	if err != nil || !result.Compacted || result.Answer != "third" || restored.shouldAutoCompact() {
		t.Fatal(result, err)
	}
}

type failureAt struct {
	*mockProvider
	calls int
	cause error
}

func (p *failureAt) Complete(ctx context.Context, r provider.TurnRequest) (provider.TurnResponse, error) {
	p.calls++
	if p.calls == 2 {
		return provider.TurnResponse{}, p.cause
	}
	return p.mockProvider.Complete(ctx, r)
}

func TestWindowRejectionAndInterruption(t *testing.T) {
	for _, tc := range []struct {
		msg                  string
		cause                error
		recover, interrupted bool
	}{
		{"rejected", errors.New("400 context_length_exceeded"), true, false},
		{"outage", errors.New("provider unavailable"), false, true},
		{"cancel", context.Canceled, false, false},
	} {
		t.Run(tc.msg, func(t *testing.T) {
			p := &failureAt{mockProvider: newMockProvider("test", "unknown", observed(), completeText("progress"), completeText("done")), cause: tc.cause}
			s, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), Compaction: CompactionConfig{MaxContextTokens: 10000}})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			r, err := s.RunTurn(t.Context(), "request")
			if (err == nil) != tc.recover || r.Interrupted != tc.interrupted || r.Compacted != tc.recover {
				t.Fatal(r, err)
			}
			if s.LearningSnapshot().Unfinished == tc.recover {
				t.Fatal("incorrect manual learning status")
			}
			if tc.recover && (r.Answer != "done" || p.calls != 4 || r.Steps != 2) {
				t.Fatal("wrong recovery", r)
			}
			if !tc.recover && (p.calls != 2 || !errors.Is(err, tc.cause)) {
				t.Fatal("unsafe retry", p.calls, err)
			}
		})
	}
}

func TestInvalidSummaryRetainsOriginalTurn(t *testing.T) {
	obs := observed()
	obs.Usage.UncachedInput = 900
	for _, invalid := range []provider.TurnResponse{{Text: "partial", StopReason: provider.StopMaxTokens}, {Text: "blocked", StopReason: provider.StopOther}, observed(), completeText("")} {
		invalid.Usage.Output = 31
		p := newMockProvider("test", "mock", obs, invalid, completeText("answer"))
		warning := false
		s, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), Compaction: CompactionConfig{MaxContextTokens: 1000}, OnEvent: func(ev TurnEvent) {
			if ev.Kind == "compact_warning" {
				warning = true
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.RunTurn(t.Context(), "request")
		if err != nil || r.Compacted || !warning || s.TotalUsage().Output != 34 || len(s.History()) != 4 || s.History()[2].Role != provider.RoleTool {
			t.Fatal(r, err)
		}
		s.Close()
	}
}

func TestStreamingReviewOutageStillDisplaysDraftOnce(t *testing.T) {
	p := &streamingReviewProvider{mockProvider: newMockProvider("test", "mock", observed(), completeText("draft"))}
	var visible strings.Builder
	s, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), EvidenceReviewMinTools: 1, OnDelta: func(d provider.StreamDelta) {
		if d.Kind == provider.DeltaText {
			visible.WriteString(d.Text)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.RunTurn(t.Context(), "check")
	if err != nil || r.EvidenceReview != "unavailable" || r.Answer != "draft" || visible.String() != "draft" {
		t.Fatal(r, visible.String(), err)
	}
}

func TestExhaustedOrCanceledToolBatchSkipsFold(t *testing.T) {
	for _, cancelTurn := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		a := observed()
		a.Usage.UncachedInput = 900
		p := newMockProvider("test", "small", a, completeText("final"))
		steps := 1
		if cancelTurn {
			steps = 3
		}
		s, err := NewSession(SessionConfig{
			Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly),
			GuardConfig: LoopGuardConfig{MaxSteps: steps}, Compaction: CompactionConfig{MaxContextTokens: 1000},
			OnEvent: func(e TurnEvent) {
				if e.Kind == "tool_done" && cancelTurn {
					cancel()
				}
				if e.Checkpoint != nil {
					t.Fatal("unexpected background review")
				}
			},
		})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		res, err := s.RunTurn(ctx, "inspect")
		cancel()
		if cancelTurn {
			if !errors.Is(err, context.Canceled) || res.Interrupted || len(p.requests) != 1 {
				t.Fatal(res, err)
			}
		} else if err != nil || !res.StepLimited || res.Compacted || len(p.requests) != 2 || s.History()[2].Role != provider.RoleTool {
			t.Fatal("lost last batch", res, err)
		}
		s.Close()
	}
}

func TestFoldKeepsRequestAnchor(t *testing.T) {
	p := newMockProvider("test", "small", completeText("summary"))
	s, err := NewSession(SessionConfig{Provider: p, Compaction: CompactionConfig{KeepRecentMessages: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.history = []provider.Message{provider.NewUserMessage("one"), provider.NewAssistantMessage(completeText("past")), provider.NewUserMessage("anchor"), provider.NewUserMessage("new")}
	s.origins = []Origin{OriginUser, "", OriginHook, OriginUser}
	r, err := s.compact(t.Context(), 3, true)
	snap := s.LearningSnapshot()
	if err != nil || r.DroppedCount != 2 || snap.LastTurn != 3 || !snap.Synthetic[2] || snap.Request.Messages[2].Content != "anchor" {
		t.Fatal("lost task scope", r, err)
	}
}

func TestLearningResumesInterruptedTurn(t *testing.T) {
	store, path := openTraceStore(t)
	user := provider.NewUserMessage("verify queue")
	result := provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "result", ToolName: "lookup", Content: "queue returned one record"}})
	for _, ev := range []SessionEvent{
		{Type: EventMessage, Message: &user},
		{Type: EventMessage, Message: &result},
		{Type: EventTurn, Turn: &TurnTrace{Seq: 1, Error: "interrupted"}},
		{Type: EventSnapshot, Snapshot: []provider.Message{user, result}},
	} {
		if err := store.Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(SessionConfig{Provider: newMockProvider("test", "small", completeText("done")), Store: next})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.LearningSnapshot().Unfinished {
		t.Fatal("snapshot hid an interrupted turn")
	}
	if _, err := s.RunTurn(t.Context(), "new task"); err != nil || s.LearningSnapshot().Unfinished {
		t.Fatal("previous interruption leaked into completed task", err)
	}
}
