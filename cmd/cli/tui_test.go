package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type stubProvider struct {
	name  string
	model string
}

func (s stubProvider) Name() string  { return s.name }
func (s stubProvider) Model() string { return s.model }
func (s stubProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	return provider.TurnResponse{Text: "ok"}, nil
}

func TestBubbleTeaTUI_StateStreamingToolsAndThinkingToggle(t *testing.T) {
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "read_file",
		Description: "read file",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler:     func(ctx context.Context, args json.RawMessage) (string, error) { return "hi", nil },
	}); err != nil {
		t.Fatal(err)
	}

	sess, err := agent.NewSession(agent.SessionConfig{
		Provider: stubProvider{name: "openai_responses", model: "gpt-6.3-astra"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	m := newTUIModel(tuiConfig{
		rootCtx:  context.Background(),
		sess:     sess,
		reg:      reg,
		skills:   []skill.Skill{{Name: "kb-audit", RelPath: "skills/kb-audit/SKILL.md", Description: "audit docs"}},
		mcpCount: 2,
		rootDir:  ".",
	})

	// 1. 窗口初始化
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	m = updated.(tuiModel)
	if !m.ready {
		t.Fatalf("expected TUI ready after WindowSizeMsg")
	}

	// 2. 流式思考 + 工具卡片 + 流式正文 + 收尾底栏
	updated, _ = m.Update(tuiEventMsg{Kind: "step_start", Step: 1, Provider: "openai_responses", Model: "gpt-6.3-astra"})
	m = updated.(tuiModel)
	updated, _ = m.Update(tuiDeltaMsg{Kind: provider.DeltaThinking, Text: "Planning lookup..."})
	m = updated.(tuiModel)
	if m.state != stateThinking {
		t.Fatalf("expected stateThinking, got %s", m.state)
	}

	updated, _ = m.Update(tuiEventMsg{
		Kind: "tool_calls",
		Step: 1,
		Tools: []agent.ToolEventItem{
			{CallID: "c1", Name: "read_file", Args: `{"path":"docs/kb/auth.md"}`},
		},
	})
	m = updated.(tuiModel)
	if m.state != stateTools {
		t.Fatalf("expected stateTools, got %s", m.state)
	}

	updated, _ = m.Update(tuiEventMsg{
		Kind:     "tool_done",
		Step:     1,
		Duration: 3 * time.Millisecond,
		Tools: []agent.ToolEventItem{
			{CallID: "c1", Name: "read_file", Args: `{"path":"docs/kb/auth.md"}`, Output: "line1\nline2"},
		},
	})
	m = updated.(tuiModel)

	updated, _ = m.Update(tuiDeltaMsg{Kind: provider.DeltaText, Text: "认证超时是 30s。"})
	m = updated.(tuiModel)
	if m.state != stateStreaming {
		t.Fatalf("expected stateStreaming, got %s", m.state)
	}

	updated, _ = m.Update(tuiTurnDone{
		res: agent.TurnResult{
			Answer:   "认证超时是 30s。",
			Steps:    2,
			Usage:    provider.NormalizedUsage{UncachedInput: 1000, CacheRead: 500, Output: 100, Reasoning: 40},
			Stats:    agent.GuardStats{WeightedUsed: 1500, BudgetLimit: 100000},
			Duration: 2 * time.Second,
		},
	})
	m = updated.(tuiModel)
	if m.state != stateIdle {
		t.Fatalf("expected stateIdle after turn done, got %s", m.state)
	}

	view := m.View()
	for _, want := range []string{"gpt-6.3-astra", "Planning lookup...", "read_file", "认证超时是 30s。", "IDLE"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected View() to contain %q\nview:\n%s", want, view)
		}
	}

	// 3. Ctrl+T 折叠思考块
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	m = updated.(tuiModel)
	if !m.hideThinking {
		t.Fatalf("expected hideThinking=true after Ctrl+T")
	}
	collapsedView := m.View()
	if strings.Contains(collapsedView, "Planning lookup...") || !strings.Contains(collapsedView, "press Ctrl+T to expand") {
		t.Fatalf("expected thinking block collapsed after Ctrl+T")
	}
}

func TestSplitDroppedAttachment(t *testing.T) {
	cases := []struct {
		in         string
		wantPath   string
		wantPrompt string
	}{
		{
			in:         `/Users/modao/Desktop/Screenshot\ 2026-12-14\ at\ 20.40.png 帮我看看这个报错`,
			wantPath:   `/Users/modao/Desktop/Screenshot 2026-12-14 at 20.40.png`,
			wantPrompt: `帮我看看这个报错`,
		},
		{
			in:         `'/Users/modao/Desktop/My Screen.PNG' explain this`,
			wantPath:   `/Users/modao/Desktop/My Screen.PNG`,
			wantPrompt: `explain this`,
		},
		{
			in:         `"/tmp/doc.pdf"`,
			wantPath:   `/tmp/doc.pdf`,
			wantPrompt: ``,
		},
	}
	for _, tc := range cases {
		gotPath, gotPrompt := splitDroppedAttachment(tc.in)
		if gotPath != tc.wantPath || gotPrompt != tc.wantPrompt {
			t.Fatalf("splitDroppedAttachment(%q) = (%q, %q), want (%q, %q)", tc.in, gotPath, gotPrompt, tc.wantPath, tc.wantPrompt)
		}
	}
}
