package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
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

func TestIMECursorCoordsAndWriter(t *testing.T) {
	reg := tool.NewRegistry()
	sess, err := agent.NewSession(agent.SessionConfig{
		Provider: stubProvider{name: "openai_responses", model: "gpt-6.3-astra"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	m := newTUIModel(tuiConfig{
		rootCtx: context.Background(),
		sess:    sess,
		reg:     reg,
		rootDir: ".",
	})

	// 1. 窗口初始化：32 行高 -> header(3) + viewport(25) + input top border(1) + content(1) = row 30
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m = updated.(tuiModel)
	_ = m.View()

	col, row, ok := m.imeCursor.Get()
	if !ok || col != 5 || row != 30 {
		t.Fatalf("empty input cursor = (%d, %d, %v), want (5, 30, true)", col, row, ok)
	}

	// 2. 输入中文宽字符 "你好"（显示宽度 4）-> col = 5 + 4 = 9
	m.input.SetValue("你好")
	m.input.CursorEnd()
	_ = m.View()
	col, row, ok = m.imeCursor.Get()
	if !ok || col != 9 || row != 30 {
		t.Fatalf("CJK input cursor = (%d, %d, %v), want (9, 30, true)", col, row, ok)
	}

	// 3. 左移 1 个字符到 "你|好" -> col = 5 + 2 = 7
	m.input.SetCursor(1)
	_ = m.View()
	col, row, ok = m.imeCursor.Get()
	if !ok || col != 7 || row != 30 {
		t.Fatalf("mid-CJK input cursor = (%d, %d, %v), want (7, 30, true)", col, row, ok)
	}

	// 4. 超长中文文本不得把输入框撑折成多行，且光标列保持在输入框内
	m.input.SetValue(strings.Repeat("你好世界", 40))
	m.input.CursorEnd()
	if h := lipgloss.Height(m.renderInput()); h != 3 {
		t.Fatalf("expected input box height to remain 3 for long CJK input, got %d", h)
	}
	_ = m.View()
	col, row, ok = m.imeCursor.Get()
	if !ok || row != 30 || col < 5 || col > m.width-2 {
		t.Fatalf("overflow CJK cursor = (%d, %d, %v), want row=30 col in [5,%d]", col, row, ok, m.width-2)
	}

	// 5. imeCursorWriter 必须替换 Bubble Tea flush() 末尾的底部 CUP，且返回原始 len(p)
	var buf bytes.Buffer
	state := &imeCursorState{}
	state.Set(9, 30, true)
	w := &imeCursorWriter{out: &buf, state: state}

	frame := []byte(ansi.CursorHomePosition + "line1\r\nline2" + ansi.CursorPosition(0, 32))
	n, err := w.Write(frame)
	if err != nil {
		t.Fatalf("Write(frame) error: %v", err)
	}
	if n != len(frame) {
		t.Fatalf("Write(frame) returned n=%d, want len(frame)=%d", n, len(frame))
	}
	wantFrame := ansi.CursorHomePosition + "line1\r\nline2" + ansi.CursorPosition(9, 30)
	if buf.String() != wantFrame {
		t.Fatalf("rewritten frame = %q, want %q", buf.String(), wantFrame)
	}

	// 6. 非渲染帧的控制序列（enter/exit alt-screen、单条 CursorHomePosition）原样透传
	buf.Reset()
	for _, ctrl := range []string{ansi.SetAltScreenSaveCursorMode, ansi.CursorHomePosition, ansi.ResetAltScreenSaveCursorMode} {
		n, err := w.Write([]byte(ctrl))
		if err != nil || n != len(ctrl) {
			t.Fatalf("Write(%q) = (%d, %v)", ctrl, n, err)
		}
	}
	wantCtrl := ansi.SetAltScreenSaveCursorMode + ansi.CursorHomePosition + ansi.ResetAltScreenSaveCursorMode
	if buf.String() != wantCtrl {
		t.Fatalf("control sequences = %q, want %q", buf.String(), wantCtrl)
	}

	// 7. 编译期 + 运行期验证 imeTTYWriter 满足 Bubble Tea 所需的 term.File 接口
	var _ term.File = newIMETTYWriter(os.Stdout, state)
}

func TestIMECursorWriter_EndToEndWithBubbleTeaRenderer(t *testing.T) {
	reg := tool.NewRegistry()
	sess, err := agent.NewSession(agent.SessionConfig{
		Provider: stubProvider{name: "openai_responses", model: "gpt-6.3-astra"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	m := newTUIModel(tuiConfig{
		rootCtx: context.Background(),
		sess:    sess,
		reg:     reg,
		rootDir: ".",
	})

	var out bytes.Buffer
	imeOut := &imeCursorWriter{out: &out, state: m.imeCursor}
	prog := tea.NewProgram(
		m,
		tea.WithInput(nil),
		tea.WithOutput(imeOut),
		tea.WithAltScreen(),
		tea.WithoutSignals(),
	)

	done := make(chan error, 1)
	go func() {
		_, runErr := prog.Run()
		done <- runErr
	}()

	// 发送窗口尺寸与中文字符，等待真实 standardRenderer.flush() 渲染后退出
	prog.Send(tea.WindowSizeMsg{Width: 100, Height: 32})
	time.Sleep(60 * time.Millisecond)
	prog.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("你好")})
	time.Sleep(80 * time.Millisecond)
	prog.Send(tea.QuitMsg{})

	if err := <-done; err != nil {
		t.Fatalf("prog.Run() error: %v", err)
	}

	rendered := out.String()
	wantCursor := ansi.CursorPosition(9, 30)
	if !strings.Contains(rendered, wantCursor) {
		t.Fatalf("expected Bubble Tea rendered output to contain IME cursor sequence %q", wantCursor)
	}
	bottomLeft := ansi.CursorPosition(0, 32)
	if strings.Contains(rendered, bottomLeft) {
		t.Fatalf("expected Bubble Tea bottom-left cursor reset %q to be stripped from alt-screen frames", bottomLeft)
	}
}
