package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func streamModel(t testing.TB) tuiModel {
	t.Helper()
	reg := tool.NewRegistry()
	s, err := agent.NewSession(agent.SessionConfig{Provider: stubProvider{"test", "local-test"}, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	m := newTUIModel(tuiConfig{rootCtx: t.Context(), sess: s, reg: reg, rootDir: "."})
	u, _ := m.Update(tea.WindowSizeMsg{Width: 150, Height: 44})
	return u.(tuiModel)
}

func TestStreamBridgeSlowReceiverAndStepBoundary(t *testing.T) {
	m := streamModel(t)
	started, release := make(chan struct{}), make(chan struct{})
	sent := make(chan tea.Msg, 8)
	first := true
	b := tuiBridge{send: func(msg tea.Msg) {
		if first {
			first = false
			close(started)
			<-release
		}
		sent <- msg
	}}
	go b.onDelta(provider.StreamDelta{Kind: provider.DeltaThinking, Text: "observe"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("no scheduled frame")
	}
	received := make(chan struct{})
	go func() {
		b.onDelta(provider.StreamDelta{Kind: provider.DeltaThinking, Text: " again"})
		for _, s := range []string{"你", "好"} {
			b.onDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: s})
		}
		close(received)
		b.onEvent(agent.TurnEvent{Kind: "step_done"})
	}()
	select {
	case <-received:
		close(release)
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("stream blocked by UI")
	}
	for i := 0; i < 3; i++ {
		select {
		case msg := <-sent:
			if _, ok := msg.(tuiEventMsg); ok != (i == 2) {
				t.Fatalf("message %d: %T", i, msg)
			}
			next, _ := m.Update(msg)
			m = next.(tuiModel)
		case <-time.After(2 * time.Second):
			t.Fatal("missing frame")
		}
	}
	if m.activeIdx != -1 || len(m.blocks) != 3 || m.blocks[1].text != "observe again" || m.blocks[2].text != "你好" {
		t.Fatal("premature step boundary or reordered text")
	}
}

func TestReviewPreviewIsTransient(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		m := streamModel(t)
		send := func(msg tea.Msg) { u, _ := m.Update(msg); m = u.(tuiModel) }
		send(tuiFrame{{Kind: deltaDraft, Text: "provisional "}, {Kind: deltaDraft, Text: "claim"}})
		send(tuiEventMsg{Kind: "step_done"})
		send(tuiEventMsg{Kind: "step_start", Message: agent.EvidenceReviewLabel})
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "Draft · unverified") || !strings.Contains(view, "provisional claim") || !strings.Contains(view, "REVIEW") || m.lastBlockHasAssistantText() {
			t.Fatal(view)
		}
		if cancel {
			send(tuiTurnDone{err: context.Canceled})
		} else {
			send(tuiFrame{{Kind: provider.DeltaText, Text: "verified answer"}})
			send(tuiTurnDone{res: agent.TurnResult{Answer: "verified answer", EvidenceReview: "revised"}})
		}
		view = ansi.Strip(m.View())
		if strings.Contains(view, "provisional") || m.draft != "" || (!cancel && strings.Count(view, "verified answer") != 1) {
			t.Fatal(view)
		}
	}
}

func TestParallelToolCardProgress(t *testing.T) {
	m := streamModel(t)
	items := []agent.ToolEventItem{{CallID: "a", Name: "slow"}, {CallID: "b", Name: "fast"}, {CallID: "c", Name: "skipped", Denied: true}}
	update := func(kind string, tools []agent.ToolEventItem) {
		u, _ := m.Update(tuiEventMsg{Kind: kind, Step: 2, Tools: tools})
		m = u.(tuiModel)
	}
	update("tool_calls", items)
	update("tool_progress", []agent.ToolEventItem{{CallID: "b", Output: "ok"}})
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "2/3 complete") || !strings.Contains(view, "✓ fast") || !strings.Contains(view, "▶ slow") || items[1].Output != "" {
		t.Fatal(view)
	}
	update("tool_done", items)
	if !m.blocks[1].done || strings.Contains(ansi.Strip(m.View()), "2/3 complete") {
		t.Fatal("stale progress")
	}
}

func TestTranscriptScrollAndDelayedMarkdown(t *testing.T) {
	m := streamModel(t)
	update := func(msg tea.Msg) tea.Cmd { u, cmd := m.Update(msg); m = u.(tuiModel); return cmd }
	for i := 0; i < 80; i++ {
		m.blocks = append(m.blocks, chatBlock{kind: blkUser, text: fmt.Sprintf("line-%d", i)})
	}
	m.syncViewport(true)
	update(tea.KeyMsg{Type: tea.KeyPgUp})
	old := m.viewport.View()
	update(tuiFrame{{Kind: provider.DeltaThinking, Text: "thinking"}, {Kind: provider.DeltaText, Text: "**stream"}})
	update(tuiFrame{{Kind: provider.DeltaText, Text: "ed**"}})
	if m.viewport.AtBottom() || m.viewport.View() != old {
		t.Fatal("lost scroll position")
	}
	update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if m.viewport.View() == old {
		t.Fatal("mouse did not scroll")
	}
	cmd := update(tuiTurnDone{res: agent.TurnResult{Answer: "**streamed**"}})
	if m.viewport.AtBottom() {
		t.Fatal("turn completion broke scrollback")
	}
	firstResize := update(tea.WindowSizeMsg{Width: 115, Height: 24})
	resized := update(tea.WindowSizeMsg{Width: 92, Height: 24})
	if update(firstResize()) != nil {
		t.Fatal("superseded resize started a render")
	}
	update(cmd())
	i := len(m.blocks) - 2
	if m.blocks[i].rich != "" {
		t.Fatal("accepted stale width")
	}
	result := update(resized())()
	update(result)
	if m.blocks[i].rich == "" || m.blocks[i].text != "**streamed**" {
		t.Fatal("lost raw text or formatting")
	}
	update(tea.KeyMsg{Type: tea.KeyCtrlT})
	var full []string
	for _, b := range m.blocks {
		full = append(full, m.renderBlock(b, m.viewport.Width-4))
	}
	if strings.Join(full, "\n\n") != strings.Join(m.viewport.lines, "\n") {
		t.Fatal("cached layout differs from full render")
	}
	m.input.SetValue("/clear")
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(result)
	if len(m.blocks) != 1 || strings.Contains(m.View(), "streamed") {
		t.Fatal("cleared transcript reappeared")
	}
}

func BenchmarkTUIStream(b *testing.B) {
	for _, n := range []int{0, 20, 100} {
		for _, batch := range []int{1, 10} {
			b.Run(fmt.Sprintf("history=%d/batch=%d", n, batch), func(b *testing.B) {
				m := streamModel(b)
				m.opStartedAt = time.Now()
				m.blocks = append(m.blocks, chatBlock{kind: blkUser, text: "Review the results."})
				for i := 0; i < n; i++ {
					m.blocks = append(m.blocks, chatBlock{kind: blkThinking, text: strings.Repeat("Checking observed results against the current goal. ", 10), done: true}, chatBlock{kind: blkTools, done: true, step: i + 1, tools: []agent.ToolEventItem{{Name: "read_file", Args: "{}", Output: strings.Repeat("sample output\n", 100)}}})
				}
				m.syncViewport(true)
				frame := make(tuiFrame, batch)
				for i := range frame {
					frame[i] = tuiDeltaMsg{Kind: provider.DeltaText, Text: "增量"}
				}
				base := len(m.blocks)
				for b.Loop() {
					m.blocks = m.blocks[:base]
					m.viewport.invalidate(base)
					m.activeIdx = -1
					for j := 0; j < 60/batch; j++ {
						u, _ := m.Update(frame)
						m = u.(tuiModel)
						_ = m.View()
					}
				}
			})
		}
	}
}

func TestPanelHeightRestoresPage(t *testing.T) {
	m := streamModel(t)
	m.blocks = append(m.blocks, chatBlock{kind: blkUser, text: strings.Repeat("history\n", 60) + "last line"})
	m.syncViewport(true)
	before := m.viewport.View()
	m.input.SetValue("/model")
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(tuiModel)
	if m.state != stateModelPicker || m.viewport.View() == before {
		t.Fatal("picker not displayed")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(tuiModel)
	if m.viewport.View() != before {
		t.Fatal("did not restore full page")
	}
}

func TestPendingAndSavedNoticesSurviveScrolling(t *testing.T) {
	m := streamModel(t)
	m.state = stateThinking
	l := m.cfg.learner
	l.ready = &learn.Proposal{SkillName: "example", Action: "merge"}
	l.pending = 2
	if s := ansi.Strip(m.renderHeader()); !strings.Contains(s, "2 pending") || !strings.Contains(s, "when idle") {
		t.Fatal(s)
	}
	m.state = stateIdle
	if s := ansi.Strip(m.renderHeader()); !strings.Contains(s, "Ctrl+L") {
		t.Fatal(s)
	}
	l.ready = nil
	l.lastMerge = "example v2"
	if s := ansi.Strip(m.renderHeader()); !strings.Contains(s, "RSI saved") {
		t.Fatal(s)
	}
}
