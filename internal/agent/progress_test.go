package agent

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestProgressSignalsAreBoundedAndBatchScoped(t *testing.T) {
	bad := provider.ToolResult{ToolName: "exec", Content: "exit_code: 2\nno result"}
	good := provider.ToolResult{ToolName: "exec", Content: "exit_code: 0\nok"}
	read := provider.ToolResult{ToolName: "read_skill"}
	var p progressReview
	for _, batch := range [][]provider.ToolResult{{bad, bad}, {good, bad}, {bad}, {read}} {
		if note := p.afterBatch(7, batch, false); note != "" {
			t.Fatal("parallel sibling or cleared failure triggered review", note)
		}
	}
	if note := p.afterBatch(7, []provider.ToolResult{bad}, false); !strings.Contains(note, "separate batches") {
		t.Fatal(note)
	}
	if note := p.afterBatch(7, []provider.ToolResult{good, good}, false); note == "" || p.observations != 3 {
		t.Fatal("lost threshold crossing or draft review count", note, p)
	}
	if p.afterBatch(7, []provider.ToolResult{bad}, true) != "" {
		t.Fatal("review repeated")
	}
	var off progressReview
	if off.afterBatch(0, []provider.ToolResult{good}, true) != "" || off.observations != 1 {
		t.Fatal("disabled progress must preserve the draft review count")
	}
}

func TestProgressUnknownIsNotCounterevidence(t *testing.T) {
	var p progressReview
	unknown := provider.ToolResult{ToolName: "exec", IsError: true, Content: `{"error":"timeout"}`}
	for range 2 {
		if p.afterBatch(5, []provider.ToolResult{unknown}, false) != "" {
			t.Fatal("inconclusive executions triggered an error signal")
		}
	}
}

func TestProgressOnNormalStepPreservesToolsAndProvenance(t *testing.T) {
	store, path := openTraceStore(t)
	p := &streamingReviewProvider{mockProvider: newMockProvider("test", "selected", observed(), observed(), completeText("done"), observed(), completeText("more"))}
	s, err := NewSession(SessionConfig{Provider: p, Store: store, Registry: newEchoRegistry(t, tool.RiskReadOnly), ProgressReviewAfterTools: 1, ThinkingLevel: provider.ThinkingMedium, SystemPrompt: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.RunTurn(t.Context(), "goal")
	if err != nil || r.Steps != 3 || len(p.requestsSeen) != 3 {
		t.Fatal("extra step", r, err)
	}
	next := p.requestsSeen[1]
	if next.DisableToolUse || next.ThinkingLevel != provider.ThinkingMedium || next.SystemPrompt != "stable" || !reflect.DeepEqual(next.Tools, p.requestsSeen[0].Tools) {
		t.Fatal("changed settings")
	}
	if len(next.Messages) != 4 || next.Messages[2].ToolResults[0].CallID != next.Messages[1].ToolCalls[0].ID || !strings.Contains(next.Messages[3].Content, progressPrompt) {
		t.Fatal("early reminder or unpaired result", next.Messages)
	}
	snap := s.LearningSnapshot()
	if snap.LastTurn != 0 || !snap.Synthetic[3] || len(snap.Synthetic) != 1 {
		t.Fatal("prompt became evidence", snap.Synthetic)
	}
	_, err = s.RunTurn(t.Context(), "continue")
	if err != nil {
		t.Fatal(err)
	}
	ev := loadAllEvents(t, path)
	count := 0
	for _, e := range ev {
		if e.OriginSubtype == SubtypeProgressReview {
			if e.Origin != OriginHook {
				t.Fatal("wrong origin")
			}
			count++
		}
	}
	_, msgs, _, origins := replayWithOrigins(ev)
	if count != 2 || !reflect.DeepEqual(msgs, s.History()) || latestInput(msgs, origins) != len(snap.Request.Messages) {
		t.Fatal("lost turn boundary on replay", count)
	}
}

func TestProgressRespectsDenialAndExhaustion(t *testing.T) {
	for _, limit := range []int{1, 3} {
		p := newMockProvider("test", "chosen", observed(), completeText("stopped"))
		s, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskSideEffect), Approver: DenyAllApprover{}, GuardConfig: LoopGuardConfig{MaxSteps: limit}, ProgressReviewAfterTools: 2})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.RunTurn(t.Context(), "check")
		s.Close()
		if err != nil || r.DeniedCalls != 1 || len(p.requests) != 2 {
			t.Fatal(r, err)
		}
		msgs := p.requests[1].Messages
		if had := strings.Contains(msgs[len(msgs)-1].Content, progressPrompt); had != (limit > 1) {
			t.Fatal("incorrect boundary", limit, msgs)
		}
	}
}

func TestWorkingMemoryAcrossFold(t *testing.T) {
	a, b := observed(), observed()
	b.ToolCalls[0].ID = "last"
	b.Usage.UncachedInput = 900
	store, path := openTraceStore(t)
	const memo = "Scope: keep approved work. A disproved by check t. B unresolved."
	p := &streamingReviewProvider{mockProvider: newMockProvider("test", "chosen", a, b, completeText(memo), completeText("resume B"))}
	s, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), Store: store, ProgressReviewAfterTools: 2, Compaction: CompactionConfig{MaxContextTokens: 1000, KeepRecentMessages: 2}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.RunTurn(t.Context(), "keep approved work")
	if err != nil || !r.Compacted || len(p.requestsSeen) != 4 {
		t.Fatal(r, err)
	}
	c := p.requestsSeen[2]
	transcript := c.Messages[0].Content
	if !strings.Contains(c.SystemPrompt, "ruled out") || !strings.Contains(transcript, "tool_result t echo") || strings.Contains(transcript, "tool_result last") {
		t.Fatal("wrong evidence boundary", transcript)
	}
	h := p.requestsSeen[3].Messages
	if len(h) != 6 || !strings.Contains(h[0].Content, memo) || h[2].Content != "keep approved work" || h[4].ToolResults[0].CallID != "last" || !strings.Contains(h[5].Content, progressPrompt) {
		t.Fatal(h)
	}
	_, log, _, origins := replayWithOrigins(loadAllEvents(t, path))
	if !reflect.DeepEqual(log, s.History()) || origins[0] != OriginCompaction || origins[5] != OriginHook || !s.LearningSnapshot().Synthetic[5] {
		t.Fatal("replay changed sources")
	}
}

func TestHandoffDistinguishesSourcesAndKeepsResultTail(t *testing.T) {
	h := buildCompactedHistory("old inference", []provider.Message{
		provider.NewUserMessage("progress reminder"),
		provider.NewUserMessage("continue generation"),
		provider.NewUserMessage("new constraint"),
		provider.NewToolResultsMessage([]provider.ToolResult{{ToolName: "echo", CallID: "x", Content: "head" + strings.Repeat("中", 700) + "final status"}}),
	})
	tr := formatHistoryForCompaction(h, []Origin{OriginCompaction, OriginCompaction, OriginHook, OriginSynthetic, OriginUser, ""})
	for _, s := range []string{"prior summary]\n[Conversation Summary]", "hook]\nprogress reminder", "user]\nnew constraint", "tool_result x echo", "head", "final status"} {
		if !strings.Contains(tr, s) {
			t.Fatal(s, tr)
		}
	}
	if strings.Contains(tr, compactionAckText) || strings.Contains(tr, "continue generation") {
		t.Fatal("included synthetic context")
	}
}

func TestCancelDuringFoldDoesNotLeaveReminder(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store, path := openTraceStore(t)
	a := observed()
	a.Usage.UncachedInput = 900
	p := newMockProvider("test", "chosen", a, completeText("memo"))
	s, err := NewSession(SessionConfig{
		Provider: p, Store: store, Registry: newEchoRegistry(t, tool.RiskReadOnly),
		ProgressReviewAfterTools: 1, Compaction: CompactionConfig{MaxContextTokens: 1000},
		OnEvent: func(e TurnEvent) {
			if e.Kind == "before_compact" {
				cancel()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.RunTurn(ctx, "scope"); err != context.Canceled {
		t.Fatal(err)
	}
	for _, e := range loadAllEvents(t, path) {
		if e.OriginSubtype == SubtypeProgressReview {
			t.Fatal("unconsumed progress note on canceled turn")
		}
	}
}
