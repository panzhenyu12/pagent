package main

import (
	"context"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type liveStub struct{ calls int }

func (*liveStub) Name() string  { return "stub" }
func (*liveStub) Model() string { return "local" }
func (s *liveStub) Complete(_ context.Context, _ provider.TurnRequest) (provider.TurnResponse, error) {
	s.calls++
	return provider.TurnResponse{Text: "reviewed", StopReason: provider.StopEndTurn}, nil
}

func TestLiveOnlyAfterExactDraft(t *testing.T) {
	live := &liveStub{}
	user := provider.NewUserMessage("synthetic")
	draft := provider.Message{Role: provider.RoleAssistant, Content: "draft"}
	p := replay{Provider: live, messages: []provider.Message{user, draft}, steps: []agent.StepTrace{{StopReason: "end_turn", Usage: provider.NormalizedUsage{Output: 17}}}}
	call := func(msgs ...provider.Message) (provider.TurnResponse, error) {
		return p.Complete(context.Background(), provider.TurnRequest{Messages: msgs})
	}
	if _, err := call(provider.NewUserMessage("changed")); err == nil {
		t.Fatal("accepted changed input")
	}
	got, err := call(user)
	if err != nil || got.Text != "draft" || got.Usage.Output != 17 || live.calls != 0 {
		t.Fatal(got, err)
	}
	if _, err := call(user, draft); err == nil {
		t.Fatal("missing review note")
	}
	note := provider.NewUserMessage("check")
	if _, err := call(user, provider.Message{Role: provider.RoleAssistant, Content: "changed"}, note); err == nil {
		t.Fatal("accepted changed draft")
	}
	if _, err := call(user, draft, draft); err == nil {
		t.Fatal("unexpected role")
	}
	got, err = call(user, draft, note)
	if err != nil || got.Text != "reviewed" || live.calls != 1 {
		t.Fatal(got, err)
	}
}
