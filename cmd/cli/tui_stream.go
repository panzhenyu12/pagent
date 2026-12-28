package main

import (
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// Only the TUI previews draft text. It never enters the transcript as an answer.
const deltaDraft provider.StreamDeltaKind = "draft"
const frameInterval = time.Second / 30

type tuiFrame []tuiDeltaMsg

type tuiBridge struct {
	autoLearn bool
	send      func(tea.Msg) // attached once before the program starts
	delivery  sync.Mutex
	mu        sync.Mutex
	pending   tuiFrame
	timer     *time.Timer
}

// The provider never waits for Bubble Tea to accept an individual token.
func (b *tuiBridge) onDelta(d provider.StreamDelta) {
	if d.Text == "" || b.send == nil {
		return
	}
	b.mu.Lock()
	b.pending = append(b.pending, tuiDeltaMsg(d))
	if b.timer == nil {
		b.timer = time.AfterFunc(frameInterval, b.flush)
	}
	b.mu.Unlock()
}

func (b *tuiBridge) onDraft(text string) {
	b.onDelta(provider.StreamDelta{Kind: deltaDraft, Text: text})
}

func (b *tuiBridge) onEvent(ev agent.TurnEvent) {
	b.flush()
	if b.send == nil {
		return
	}
	if ev.Checkpoint != nil {
		if b.autoLearn {
			b.send(prepareReview(*ev.Checkpoint))
		}
		return
	}
	b.send(tuiEventMsg(ev))
}

// A step, approval or turn boundary must not overtake an in-flight frame.
// Keep the producer lock out of Send even when the terminal is slow.
func (b *tuiBridge) flush() {
	b.delivery.Lock()
	defer b.delivery.Unlock()
	b.mu.Lock()
	frame := b.pending
	b.pending = nil
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.mu.Unlock()
	if len(frame) > 0 {
		b.send(frame)
	}
}

func (m *tuiModel) applyFrame(frame tuiFrame) {
	follow := m.viewport.AtBottom()
	for len(frame) > 0 {
		kind := frame[0].Kind
		var text strings.Builder
		for len(frame) > 0 && frame[0].Kind == kind {
			text.WriteString(frame[0].Text)
			frame = frame[1:]
		}
		switch kind {
		case provider.DeltaThinking:
			m.state = stateThinking
			m.appendStreamBlock(blkThinking, text.String())
		case deltaDraft:
			m.state = stateDrafting
			m.draft += text.String()
			m.statusText = "Draft · awaiting review"
		case provider.DeltaText:
			m.state = stateStreaming
			m.draft = ""
			m.statusText = "Streaming answer"
			m.appendStreamBlock(blkAssistant, text.String())
		}
	}
	m.syncViewport(follow)
}

func (m *tuiModel) toolProgress(ev agent.TurnEvent) {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		b := &m.blocks[i]
		if b.kind != blkTools || b.step != ev.Step || b.done {
			continue
		}
		m.viewport.invalidate(i)
		if ev.Kind == "tool_done" {
			b.tools, b.done, b.duration = ev.Tools, true, ev.Duration
			b.finished = nil
			m.statusText = fmt.Sprintf("Step %d · tools complete", ev.Step)
			return
		}
		for _, result := range ev.Tools {
			for j, item := range b.tools {
				if item.CallID == result.CallID {
					b.tools[j].IsError, b.tools[j].Output = result.IsError, result.Output
					b.finished[j] = true
					break
				}
			}
		}
		m.statusText = fmt.Sprintf("Tools %d/%d", b.countFinished(), len(b.tools))
		return
	}
}

func (b chatBlock) countFinished() int {
	n := 0
	for j, t := range b.tools {
		if t.Denied || t.Blocked || b.finished[j] {
			n++
		}
	}
	return n
}
