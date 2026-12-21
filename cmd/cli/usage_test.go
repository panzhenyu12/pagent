package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func usageModel(t *testing.T) tuiModel {
	t.Helper()
	store, err := agent.OpenSessionStore(filepath.Join(t.TempDir(), "usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Two turns, an auxiliary charge and a compaction snapshot. Last = 90%,
	// Turn = 1200 / 3000, Session = 1200 / 4800. Cache writes are not hits.
	first := provider.NewUserMessage("first")
	second := provider.NewUserMessage("second")
	for _, ev := range []agent.SessionEvent{
		{Type: agent.EventMessage, Message: &first},
		{Type: agent.EventStep, Step: &agent.StepTrace{Step: 1, Usage: provider.NormalizedUsage{UncachedInput: 1500}}},
		{Type: agent.EventTurn, Turn: &agent.TurnTrace{Seq: 1, Steps: 1}},
		{Type: agent.EventMessage, Message: &second},
		{Type: agent.EventStep, Step: &agent.StepTrace{Step: 1, Usage: provider.NormalizedUsage{UncachedInput: 1600, CacheRead: 300, CacheWrite: 100, Output: 52}}},
		{Type: agent.EventMessage, Message: &second, Origin: agent.OriginSynthetic, OriginSubtype: agent.SubtypeContinuation},
		{Type: agent.EventStep, Step: &agent.StepTrace{Step: 2, Usage: provider.NormalizedUsage{UncachedInput: 100, CacheRead: 900, Output: 18}}},
		{Type: agent.EventTurn, Turn: &agent.TurnTrace{Seq: 2, Steps: 2}},
		{Type: agent.EventUsage, Usage: &provider.NormalizedUsage{UncachedInput: 300}},
		{Type: agent.EventSnapshot, Snapshot: []provider.Message{second}},
	} {
		if err := store.Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	s, err := agent.NewSession(agent.SessionConfig{Provider: stubProvider{"openai_responses", "deepseek-flash"}, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return newTUIModel(tuiConfig{rootCtx: context.Background(), sess: s})
}

func TestCacheBarFitsAndSeparatesScopes(t *testing.T) {
	m := usageModel(t)
	for _, w := range []int{160, 120, 100, 80, 72, 60, 48, 40, 32, 24} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 32})
		m = next.(tuiModel)
		for _, state := range []tuiRunState{stateIdle, stateStreaming, stateApproval} {
			m.state = state
			m.opStartedAt = time.Now()
			m.statusText = strings.Repeat("模型忙碌", 35)
			if state == stateApproval {
				m.pendingApproval = &tuiApprovalReqMsg{}
			}
			line := ansi.Strip(m.renderStatusBar())
			m.pendingApproval = nil
			if lipgloss.Width(line) > w || lipgloss.Height(line) != 1 {
				t.Errorf("%d: overflow %q", w, line)
			}
			if w >= 60 {
				for _, want := range []string{"Last 90.0%", "Turn 40.0%", "Session 25.0%", "In 4.8k", "Out 70"} {
					if !strings.Contains(line, want) {
						t.Fatalf("%d: missing %q in %q", w, want, line)
					}
				}
			}
		}
	}
}

func TestCacheUsageShowsStepsAndReset(t *testing.T) {
	m := usageModel(t)
	m.handleSlashCommand("/usage")
	report := strings.Join(strings.Fields(m.blocks[len(m.blocks)-1].text), " ")
	for _, want := range []string{"Step Input Cached Miss Write Hit", "1 2000 300 1600 100 15.0%", "2 1000 900 100 0 90.0%", "Turn 3000 1200 1700 100 40.0%", "Session 4800 1200 3500 100 25.0%"} {
		if !strings.Contains(report, want) {
			t.Fatalf("missing %q in %s", want, report)
		}
	}
	m.handleSlashCommand("/reset")
	m.width = 100
	line := ansi.Strip(m.renderStatusBar())
	if !strings.Contains(line, "Last —") || strings.Contains(line, "40.0%") || !strings.Contains(line, "Session 25.0%") {
		t.Fatal(line)
	}
}

func TestCacheHitDistinguishesMissingAndColdInput(t *testing.T) {
	if got := cacheHit(provider.NormalizedUsage{Output: 100}); got != "—" {
		t.Fatalf("missing input: %s", got)
	}
	if got := cacheHit(provider.NormalizedUsage{CacheWrite: 100}); got != "0.0%" {
		t.Fatalf("write only: %s", got)
	}
}

func TestCacheTurnFooter(t *testing.T) {
	m := usageModel(t)
	_, steps := m.cfg.sess.UsageSnapshot()
	footer := formatTurnFooterText(m.cfg.sess.Provider(), agent.TurnResult{Usage: turnUsage(steps), Steps: len(steps)})
	line := ansi.Strip(m.renderBlock(chatBlock{kind: blkFooter, text: footer}, 60))
	if !strings.Contains(strings.Join(strings.Fields(line), " "), "Turn cache 40.0%") || lipgloss.Width(line) > 60 {
		t.Fatal(line)
	}
}
