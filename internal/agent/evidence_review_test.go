package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type streamingReviewProvider struct {
	*mockProvider
	requestsSeen []provider.TurnRequest
}

func (p *streamingReviewProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	p.requestsSeen = append(p.requestsSeen, req)
	resp, err := p.mockProvider.Complete(ctx, req)
	if req.OnDelta != nil && resp.Text != "" {
		req.OnDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: resp.Text})
	}
	return resp, err
}

func observed() provider.TurnResponse {
	return provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "t", Name: "echo", Arguments: json.RawMessage(`{"to":"2024-02-01T00:00:00Z","items":["red","blue"]}`)}}}
}
func completeText(text string) provider.TurnResponse {
	return provider.TurnResponse{StopReason: provider.StopEndTurn, Text: text, Usage: provider.NormalizedUsage{Output: 3}}
}

func TestEvidenceReviewPreservesScopeAndReplacesDraft(t *testing.T) {
	store, path := openTraceStore(t)
	p := &streamingReviewProvider{mockProvider: newMockProvider("fake", "chosen", observed(), completeText("one item"), completeText("two items"), completeText("next"))}
	var visible, preview strings.Builder
	sess, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), Store: store, SystemPrompt: "stable", WebSearch: true, MaxOutputTokens: 1729, EvidenceReviewMinTools: 1, OnDraft: func(s string) { preview.WriteString(s) }, OnDelta: func(d provider.StreamDelta) { visible.WriteString(d.Text) }})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	sess.SetThinkingLevel(provider.ThinkingMedium)
	res, err := sess.RunTurn(context.Background(), "count all items")
	if err != nil || res.Answer != "two items" || res.EvidenceReview != "revised" || visible.String() != res.Answer || res.Steps != 3 || res.Usage.Output != 6 {
		t.Fatal(res, err, visible.String())
	}
	if preview.String() != "one item" {
		t.Fatalf("unexpected draft %q", preview.String())
	}
	draft, review := p.requestsSeen[1], p.requestsSeen[2]
	if review.OnDelta != nil || !review.DisableToolUse || review.WebSearch || review.MaxTokens != 1729 || review.ThinkingLevel != provider.ThinkingMedium || review.SystemPrompt != "stable" || !reflect.DeepEqual(review.Tools, draft.Tools) || !reflect.DeepEqual(review.Messages[:len(draft.Messages)], draft.Messages) {
		t.Fatal("changed prefix or runtime configuration")
	}
	snap := sess.LearningSnapshot()
	h := snap.Request.Messages
	if len(h) != 7 || snap.LastTurn != 1 || !snap.Synthetic[0] || !snap.Synthetic[5] || snap.Synthetic[1] || h[4].Content != "one item" || !strings.HasPrefix(h[5].Content, h[0].Content) || !strings.Contains(h[5].Content, checkDraft) || h[6].Content != res.Answer {
		t.Fatal("lost original observations or revision boundary")
	}
	events := loadAllEvents(t, path)
	msgs := messageEventsOf(events)
	if msgs[0].Origin != OriginHook || msgs[5].OriginSubtype != SubtypeBeforeComplete || findTurn(t, events).EvidenceReview != "revised" {
		t.Fatal("missing provenance")
	}
	again, err := sess.RunTurn(context.Background(), "hello")
	if err != nil || again.Steps != 1 || again.EvidenceReview != "" {
		t.Fatal("review crossed turns", err)
	}
}

func TestEvidenceReviewBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name             string
		threshold, limit int
		reply            provider.TurnResponse
		status           string
	}{
		{"off", 0, 5, completeText("unexpected"), ""},
		{"below threshold", 2, 5, completeText("unexpected"), ""},
		{"at guard", 1, 2, completeText("unexpected"), ""},
		{"keep", 1, 3, completeText("KEEP"), "unchanged"},
		{"truncated", 1, 3, provider.TurnResponse{Text: "half", StopReason: provider.StopMaxTokens}, "unavailable"},
		{"no execution", 1, 3, observed(), "unavailable"},
		{"api failure", 1, 3, provider.TurnResponse{}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newMockProvider("fake", "mock", observed(), completeText("original"))
			if tc.reply.StopReason != "" {
				p.responses = append(p.responses, tc.reply)
			}
			sess, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), EvidenceReviewMinTools: tc.threshold, GuardConfig: LoopGuardConfig{MaxSteps: tc.limit}})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			r, err := sess.RunTurn(context.Background(), "list")
			h := sess.History()
			if err != nil || r.Answer != "original" || r.EvidenceReview != tc.status || h[len(h)-1].Content != r.Answer || (len(p.requests) == 3) != (tc.status != "") {
				t.Fatal(r, err, len(p.requests))
			}
		})
	}
}

func TestReviewScope(t *testing.T) {
	start := time.Date(2025, 1, 2, 1, 0, 0, 0, time.FixedZone("east", 8*3600))
	if !strings.Contains(taskAnchor(start), "2025-01-01T17:00:00Z") {
		t.Fatal("UTC reference lost")
	}
	for _, term := range []string{"join key", "subtotal", "timestamp", "group", "deduplicate"} {
		if strings.Contains(checkDraft, term) {
			t.Fatal("task-specific instruction", term)
		}
	}
}

func TestEvidenceReviewAfterContinuation(t *testing.T) {
	for _, tc := range []struct {
		name, want, status string
		last               provider.StopReason
	}{
		{"completed", "corrected", "revised", provider.StopEndTurn},
		{"still truncated", "first part", "", provider.StopMaxTokens},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &streamingReviewProvider{mockProvider: newMockProvider("test", "fixture", observed(),
				provider.TurnResponse{Text: "first ", StopReason: provider.StopMaxTokens},
				provider.TurnResponse{Text: "part", StopReason: tc.last}, completeText("corrected"))}
			var shown strings.Builder
			s, err := NewSession(SessionConfig{Provider: p, Registry: newEchoRegistry(t, tool.RiskReadOnly), EvidenceReviewMinTools: 1, MaxContinuations: 1, OnDelta: func(d provider.StreamDelta) { shown.WriteString(d.Text) }})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			r, err := s.RunTurn(context.Background(), "list")
			if err != nil || r.Answer != tc.want || shown.String() != tc.want || r.EvidenceReview != tc.status {
				t.Fatal(r, err, shown.String())
			}
		})
	}
}
