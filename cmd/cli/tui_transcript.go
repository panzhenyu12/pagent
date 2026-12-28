package main

import (
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
)

// SetContent scans every line. Keep the laid-out transcript and give Bubbles
// only the current page, even when the user scrolls during a long response.
type transcript struct {
	viewport.Model
	lines      []string
	ends       []int // end of each rendered block, excluding the transient preview
	top, width int
	hidden     bool
}

func (v *transcript) invalidate(from int) {
	v.ends = v.ends[:min(from, len(v.ends))]
}

func (v transcript) AtBottom() bool { return v.top+v.Height >= len(v.lines) }
func (v *transcript) HalfPageUp()   { v.show(v.top - v.Height/2) }
func (v *transcript) HalfPageDown() { v.show(v.top + v.Height/2) }

func (v *transcript) mouse(msg tea.MouseMsg) {
	if msg.Action == tea.MouseActionPress && !msg.Shift {
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			v.show(v.top - v.MouseWheelDelta)
			return
		case tea.MouseButtonWheelDown:
			v.show(v.top + v.MouseWheelDelta)
			return
		}
	}
	v.Model, _ = v.Model.Update(msg)
}

func (v *transcript) show(top int) {
	v.top = max(0, min(top, len(v.lines)-v.Height))
	page := v.lines[v.top:min(v.top+v.Height, len(v.lines))]
	v.SetContent(strings.Join(page, "\n"))
}

func (m *tuiModel) syncViewport(follow bool) {
	if !m.ready {
		return
	}
	v := &m.viewport
	if v.width != v.Width || v.hidden != m.hideThinking {
		v.invalidate(0)
		v.width, v.hidden = v.Width, m.hideThinking
	}
	end := 0
	if n := len(v.ends); n > 0 {
		end = v.ends[n-1]
	}
	clear(v.lines[end:])
	v.lines = v.lines[:end]
	width := max(24, v.Width-4)
	appendBlock := func(b chatBlock) {
		if len(v.lines) > 0 {
			v.lines = append(v.lines, "")
		}
		v.lines = append(v.lines, strings.Split(m.renderBlock(b, width), "\n")...)
	}
	for _, b := range m.blocks[len(v.ends):] {
		appendBlock(b)
		v.ends = append(v.ends, len(v.lines))
	}
	if m.draft != "" {
		appendBlock(chatBlock{kind: blkDraft, text: m.draft})
	}
	if follow {
		v.show(len(v.lines))
	} else {
		v.show(v.top)
	}
}

// Freeze raw text and width only. A resize or session switch may happen
// while the Markdown renderer runs.
type tuiReflow int

type markdownBlock struct {
	index     int
	raw, rich string
}
type tuiMarkdown struct {
	width  int
	blocks []markdownBlock
}

func (m *tuiModel) formatMarkdown(from int) tea.Cmd {
	job := tuiMarkdown{width: m.viewport.Width}
	for i := from; i < len(m.blocks); i++ {
		b := &m.blocks[i]
		if b.kind == blkAssistant && b.done && strings.TrimSpace(b.text) != "" {
			b.rich = ""
			job.blocks = append(job.blocks, markdownBlock{index: i, raw: b.text})
		}
	}
	if len(job.blocks) == 0 {
		return nil
	}
	return func() tea.Msg {
		r, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"), glamour.WithWordWrap(max(40, job.width-4)))
		if err != nil {
			return nil
		}
		for i, b := range job.blocks {
			if out, err := r.Render(b.raw); err == nil {
				job.blocks[i].rich = strings.TrimRight(out, "\n")
			}
		}
		return job
	}
}

func (m *tuiModel) applyMarkdown(job tuiMarkdown) {
	if job.width != m.viewport.Width {
		return
	}
	for _, r := range job.blocks {
		if r.index >= len(m.blocks) {
			continue
		}
		b := &m.blocks[r.index]
		if b.kind == blkAssistant && b.done && b.text == r.raw {
			b.rich = r.rich
			m.viewport.invalidate(r.index)
		}
	}
	m.syncViewport(m.viewport.AtBottom())
}
