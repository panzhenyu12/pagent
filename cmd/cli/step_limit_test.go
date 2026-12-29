package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type stepProvider struct {
	learningProvider
	fail bool
}

func (p *stepProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if req.DisableToolUse {
		return provider.TurnResponse{Text: "summary without verification", StopReason: provider.StopEndTurn}, nil
	}
	if strings.Contains(req.Messages[len(req.Messages)-1].Content, "UNFINISHED") {
		p.requests = append(p.requests, req)
		if p.fail {
			return provider.TurnResponse{}, errors.New("review unavailable")
		}
		return provider.TurnResponse{Text: `{"action":"create","skill_name":"trace","description":"Trace queues","changes":[{"kind":"method","scope":"queue","text":"Inspect the retry column.","quote":"retry column found"},{"kind":"pitfall","scope":"queue","text":"Ignore this.","quote":"summary without verification"}]}`}, nil
	}
	resp, err := p.learningProvider.Complete(ctx, req)
	resp.Usage.Output = 100
	return resp, err
}

func stepFixture(t *testing.T, g agent.LoopGuardConfig) (*learningController, *stepProvider, agent.TurnResult) {
	t.Helper()
	root := t.TempDir()
	store, id, err := agent.NewDailyStore(filepath.Join(root, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	p := &stepProvider{learningProvider: learningProvider{stubProvider: stubProvider{"mock", "runtime"}}}
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{Name: "logs", InputSchema: json.RawMessage(`{"type":"object"}`), RiskLevel: tool.RiskReadOnly, Handler: func(context.Context, json.RawMessage) (string, error) { return "retry column found", nil }}); err != nil {
		t.Fatal(err)
	}
	s, err := agent.NewSession(agent.SessionConfig{ID: id, Store: store, SystemPrompt: "stable", Provider: p, Registry: reg, GuardConfig: g, ThinkingLevel: provider.ThinkingMedium, MaxOutputTokens: 7062})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	on, threshold := true, 99
	c := &learningController{sess: s, catalog: skill.NewCatalog(nil), reviewRoot: filepath.Join(root, "personal"), workspace: root, cfg: harness.LearningConfig{Auto: &on, MinTools: &threshold}}
	turn, err := s.RunTurn(t.Context(), "check the queue")
	if err != nil {
		t.Fatal(err)
	}
	return c, p, turn
}

func TestStepLimitReviewAndRecovery(t *testing.T) {
	for _, retry := range []bool{false, true} {
		c, p, turn := stepFixture(t, agent.LoopGuardConfig{MaxSteps: 1})
		ref, _ := c.sess.LastRecordedTurn()
		if !turn.StoppedByGuard || !turn.StepLimited || !ref.StepLimited {
			t.Fatal(turn, ref)
		}
		snap := c.sess.LearningSnapshot().Request
		p.fail = retry
		job := c.automatic(t.Context(), &turn)
		if job == nil {
			t.Fatal("no review at step limit")
		}
		res := job()
		c.receive(res)
		if retry {
			if res.err == nil {
				t.Fatal("missing failure")
			}
			c.clear()
			p.fail = false
			c.sess.SetThinkingLevel(provider.ThinkingHigh)
			run, _, err := c.command(t.Context(), "--retry", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if result := run(); result.err != nil {
				t.Fatal(result.err)
			}
			snap.ThinkingLevel = provider.ThinkingHigh
		} else if res.err != nil || c.ready == nil {
			t.Fatal(res.err)
		}
		req := p.requests[len(p.requests)-1]
		if req.ThinkingLevel != snap.ThinkingLevel || req.SystemPrompt != snap.SystemPrompt || !reflect.DeepEqual(req.Messages[:len(snap.Messages)], snap.Messages) || !reflect.DeepEqual(req.Tools, snap.Tools) || !reflect.DeepEqual(c.sess.History(), snap.Messages) {
			t.Fatal("changed history, prefix or runtime profile")
		}
		c.clear()
		r, err := c.storedReview()
		if err != nil || r == nil || r.State != "pending" || r.Turn != ref || !strings.Contains(r.Candidate.MarkdownBody, "Inspect the retry column") || strings.Contains(r.Candidate.MarkdownBody, "Ignore this") {
			t.Fatal(err, r)
		}
		if c.automatic(t.Context(), &turn) != nil {
			t.Fatal("duplicate review")
		}
		result, err := learn.Apply(c.reviewRoot, "", r.Candidate)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.tagApplied(r.Candidate, result); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(c.reviewRoot, ".curation")); !os.IsNotExist(err) {
			t.Fatal("credited unfinished turn", err)
		}
	}
}

func TestBudgetGuardDoesNotBecomeStepLimitDuringSummary(t *testing.T) {
	c, _, turn := stepFixture(t, agent.LoopGuardConfig{MaxSteps: 2, MaxWeightedBudget: 1})
	if !turn.StoppedByGuard || turn.Steps != 2 || turn.StepLimited || c.automatic(t.Context(), &turn) != nil {
		t.Fatal(turn)
	}
	turn.StepLimited = true
	for _, modify := range []func(*agent.TurnResult){
		func(r *agent.TurnResult) { r.DeniedCalls++ },
		func(r *agent.TurnResult) { r.Stats.BlockedCalls++ },
		func(r *agent.TurnResult) { r.Truncated = true },
		func(r *agent.TurnResult) { r.Answer = "" },
	} {
		bad := turn
		modify(&bad)
		if c.automatic(t.Context(), &bad) != nil {
			t.Fatal("unexpected review", bad)
		}
	}
}

func TestManualLearnOfInterruptedPrefixTracksOnlyLocalEvidence(t *testing.T) {
	c, _, _ := stepFixture(t, agent.LoopGuardConfig{MaxSteps: 1})
	ref, _ := c.sess.LastRecordedTurn()
	if !ref.StepLimited || !c.sess.LearningSnapshot().Unfinished {
		t.Fatal("lost stop reason")
	}
	c.feedback, _ = learn.NewFeedback(c.reviewRoot, c.workspace, c.catalog)
	m := &taskModel{stubProvider{"mock", "runtime"}, []string{`{"action":"skip","local":[{"kind":"improved","link":"batch-omega","action":"previous batch-omega","observation":"queue unreadable","next_action":"recent batch-omega","check":"queue visible"}]}`}}
	snapshot := c.sess.LearningSnapshot()
	snapshot.Provider = m
	snapshot.Request.Messages = []provider.Message{provider.NewUserMessage("verify queue")}
	for i, action := range []string{"previous batch-omega", "recent batch-omega"} {
		call := provider.ToolCall{ID: action, Name: "logs", Arguments: json.RawMessage(`{"key":"` + action + `"}`)}
		res := provider.ToolResult{CallID: action, ToolName: "logs", Content: []string{"queue unreadable", "queue visible"}[i], IsError: i == 0}
		snapshot.Request.Messages = append(snapshot.Request.Messages, provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{call}}, provider.NewToolResultsMessage([]provider.ToolResult{res}))
	}
	c.sess.Reset() // no stored turn reference available
	result := c.job(t.Context(), snapshot, learn.Context, "", false, "")()
	if result.err != nil || !strings.Contains(result.effectSummary, "local improved step 1→2") {
		t.Fatal(result.err, result.effectSummary)
	}
	if line, err := c.feedback.Report(""); err != nil || !strings.Contains(line, "local improvements 1") {
		t.Fatal(line, err)
	}
	if c.sess.LearningSnapshot().Unfinished {
		t.Fatal("reset retained interruption")
	}
}
