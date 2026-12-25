package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// tuiBridge 将 Session 的 OnEvent / OnDelta 线程安全地转发给运行中的 tea.Program。
type tuiBridge struct {
	mu   sync.RWMutex
	prog *tea.Program
}

func (b *tuiBridge) attach(p *tea.Program) {
	b.mu.Lock()
	b.prog = p
	b.mu.Unlock()
}

func (b *tuiBridge) onEvent(ev agent.TurnEvent) {
	b.mu.RLock()
	p := b.prog
	b.mu.RUnlock()
	if p != nil {
		p.Send(tuiEventMsg(ev))
	}
}

func (b *tuiBridge) onDelta(d provider.StreamDelta) {
	b.mu.RLock()
	p := b.prog
	b.mu.RUnlock()
	if p != nil {
		p.Send(tuiDeltaMsg(d))
	}
}

// approve 将后台 RunTurn 的高危工具审批请求同步桥接到 Bubble Tea 主线程。
// 使用带缓冲 replyCh + ctx.Done() 双路 select，确保用户在弹窗期间按 Esc / Ctrl+C 取消时绝不死锁。
func (b *tuiBridge) approve(ctx context.Context, req agent.ApprovalRequest) (agent.ApprovalResponse, error) {
	if err := ctx.Err(); err != nil {
		return agent.ApprovalResponse{Decision: agent.ApprovalDeny}, err
	}
	b.mu.RLock()
	p := b.prog
	b.mu.RUnlock()
	if p == nil {
		return agent.ApprovalResponse{Decision: agent.ApprovalDeny, Reason: "TUI is not attached"}, nil
	}

	replyCh := make(chan agent.ApprovalResponse, 1)
	p.Send(tuiApprovalReqMsg{req: req, replyCh: replyCh})
	select {
	case resp := <-replyCh:
		return resp, nil
	case <-ctx.Done():
		return agent.ApprovalResponse{Decision: agent.ApprovalDeny}, ctx.Err()
	}
}

// Bubble Tea 消息类型
type (
	tuiEventMsg       agent.TurnEvent
	tuiDeltaMsg       provider.StreamDelta
	tuiApprovalReqMsg struct {
		req     agent.ApprovalRequest
		replyCh chan agent.ApprovalResponse
	}
	tuiTurnDone struct {
		res agent.TurnResult
		err error
	}
	tuiCompactDone struct {
		res agent.CompactionResult
		err error
	}
	tuiLearnDone struct {
		effectSummary string
		retryLimit    int
		mode          learn.Mode
		prop          *learn.Proposal
		usage         provider.NormalizedUsage
		err           error
	}
	tuiTickElapsed time.Time
)

type tuiRunState string

const (
	stateIdle         tuiRunState = "IDLE"
	stateThinking     tuiRunState = "THINKING"
	stateStreaming    tuiRunState = "STREAMING"
	stateApproval     tuiRunState = "APPROVAL"
	stateTools        tuiRunState = "TOOLS"
	stateCompacting   tuiRunState = "COMPACTING"
	stateLearning     tuiRunState = "LEARNING"
	stateLearnConfirm tuiRunState = "LEARN"
	stateModelPicker  tuiRunState = "MODELPICK"
)

// modelPickerItem 是 /model 选择列表中的一条 provider+model 预设。
type modelPickerItem struct {
	spec  string // provider.NewFromSpec 可解析的规范串，如 "claude:claude-sonnet-4-5"
	proto string // 列表展示用协议名
	model string // 列表展示用模型名
}

type blockKind string

const (
	blkInfo      blockKind = "info"
	blkUser      blockKind = "user"
	blkThinking  blockKind = "thinking"
	blkTools     blockKind = "tools"
	blkAssistant blockKind = "assistant"
	blkFooter    blockKind = "footer"
	blkAlert     blockKind = "alert"
)

type chatBlock struct {
	kind      blockKind
	title     string
	text      string
	rawMd     string // 原始 Markdown 文本（仅 blkAssistant 在 glamourize 前保存），供 resize 时重渲使用
	step      int
	tools     []agent.ToolEventItem
	done      bool
	duration  time.Duration
	isError   bool
	glamoured bool // true 表示 text 已经过 glamour 渲染，不再二次处理
}

type tuiConfig struct {
	learner         *learningController
	rootCtx         context.Context
	sess            *agent.Session
	reg             *tool.Registry
	skills          []skill.Skill
	skillCatalog    *skill.Catalog
	basePrompt      string
	harnessSource   string // "embedded" 或 harness 目录绝对路径
	harnessFP       string // 规范化 system_prompt + config 的 8 位指纹
	skillsFlag      string
	learnSkillsDir  string
	learnedCasesDir string
	mcpCount        int
	rootDir         string
	sessionPath     string
	picker          *sessionPicker
	envCfg          provider.EnvConfig
}

type tuiModel struct {
	cfg      tuiConfig
	viewport viewport.Model
	input    textinput.Model
	spinner  spinner.Model

	width  int
	height int
	ready  bool

	state        tuiRunState
	statusText   string
	opStartedAt  time.Time
	turnCancel   context.CancelFunc
	hideThinking bool

	blocks          []chatBlock
	activeIdx       int // 当前正在流式追加的 block 索引，-1 表示无
	activeKind      blockKind
	turnBlockStart  int                   // 本轮第一个流式 block 的索引（用于 glamourize），-1 表示本轮无流式
	glamourWidth    int                   // 上次构建 glamourRenderer 时的宽度，宽度变化时重建
	glamourRenderer *glamour.TermRenderer // 按宽度缓存的 renderer，nil 表示尚未初始化

	cmdHistory []string
	historyPos int

	pendingApproval *tuiApprovalReqMsg
	denyReasonMode  bool
	reasonInput     textinput.Model

	pendingLearn *learn.Proposal
	autoConfirm  bool

	modelPickerItems  []modelPickerItem
	modelPickerCursor int

	// imeCursor 与 imeCursorWriter 共享实时输入框光标坐标（1-based），
	// 用于在 Bubble Tea v1 standardRenderer.flush() 把终端硬件光标重置到屏幕左下角后，
	// 重新把真实终端光标放回输入框内，确保中文 IME 预编辑文本和候选词弹窗准确跟随输入位置。
	imeCursor *imeCursorState
}

// imeCursorState 保存最新一帧计算出的 1-based 终端光标坐标。
type imeCursorState struct {
	mu     sync.RWMutex
	col    int
	row    int
	active bool
}

func (s *imeCursorState) Set(col, row int, active bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.col = col
	s.row = row
	s.active = active
	s.mu.Unlock()
}

func (s *imeCursorState) Get() (col, row int, active bool) {
	if s == nil {
		return 0, 0, false
	}
	s.mu.RLock()
	col, row, active = s.col, s.row, s.active
	s.mu.RUnlock()
	return col, row, active
}

// imeCursorWriter 包装 Bubble Tea 的渲染输出：
// Bubble Tea v1 的 standardRenderer.flush() 在 alt-screen 模式下每帧末尾都会无条件追加
// ansi.CursorPosition(0, len(newLines))，把真实终端光标移动到最后一行第 1 列（状态栏左下角），
// 从而覆盖 View() 内任何光标定位序列并导致 IME 候选框/拼音落在底部状态栏。
// 本包装器在整帧写入终端前，将末尾的 CUP 序列替换为输入框内的精确光标坐标。
type imeCursorWriter struct {
	out   io.Writer
	state *imeCursorState
}

func (w *imeCursorWriter) Write(p []byte) (int, error) {
	if w.state != nil && bytes.HasPrefix(p, []byte(ansi.CursorHomePosition)) && len(p) > len(ansi.CursorHomePosition) {
		if col, row, ok := w.state.Get(); ok {
			body := trimTrailingCUP(p)
			seq := ansi.CursorPosition(col, row)
			out := make([]byte, 0, len(body)+len(seq))
			out = append(out, body...)
			out = append(out, seq...)
			if _, err := w.out.Write(out); err != nil {
				return 0, err
			}
			return len(p), nil
		}
	}
	return w.out.Write(p)
}

// trimTrailingCUP 若 p 以 ANSI CUP 序列（ESC [ <digits/;>* H）结尾则将其裁掉，避免光标先跳到底部再跳回。
func trimTrailingCUP(p []byte) []byte {
	if len(p) < 3 || p[len(p)-1] != 'H' {
		return p
	}
	i := len(p) - 2
	for i >= 0 && ((p[i] >= '0' && p[i] <= '9') || p[i] == ';') {
		i--
	}
	if i >= 1 && p[i] == '[' && p[i-1] == '\x1b' {
		return p[:i-1]
	}
	return p
}

// imeTTYWriter 嵌入 *os.File 以保持 term.File（Fd/Read/Close）接口能力，
// 确保 Bubble Tea 的 TTY 检测、SIGWINCH 窗口尺寸查询与终端状态恢复不受影响。
type imeTTYWriter struct {
	*os.File
	ime *imeCursorWriter
}

func newIMETTYWriter(f *os.File, state *imeCursorState) *imeTTYWriter {
	return &imeTTYWriter{
		File: f,
		ime:  &imeCursorWriter{out: f, state: state},
	}
}

func (w *imeTTYWriter) Write(p []byte) (int, error) {
	return w.ime.Write(p)
}

var (
	tuiHeaderBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#334155")).
			Padding(0, 1)
	tuiInputBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#38BDF8")).
			Padding(0, 1)
	tuiInputBusyBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#475569")).
			Padding(0, 1)
	tuiApprovalBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#F59E0B")).
			Padding(0, 1)
	tuiDangerApprovalBox = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("#F87171")).
				Padding(0, 1)
	tuiStatusBar = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#94A3B8")).
			Padding(0, 1)

	badgeIdle     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#34D399")).Padding(0, 1)
	badgeBusy     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#FBBF24")).Padding(0, 1)
	badgeThink    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#C084FC")).Padding(0, 1)
	badgeApproval = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#FB923C")).Padding(0, 1)
	badgeTools    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#38BDF8")).Padding(0, 1)

	badgeModeAsk      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#E2E8F0")).Background(lipgloss.Color("#334155")).Padding(0, 1)
	badgeModeAuto     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#38BDF8")).Padding(0, 1)
	badgeModeYOLO     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FEF2F2")).Background(lipgloss.Color("#DC2626")).Padding(0, 1)
	badgeModeReadOnly = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#A5B4FC")).Padding(0, 1)
)

func newTUIModel(cfg tuiConfig) tuiModel {
	if cfg.learner == nil {
		cfg.learner = &learningController{sess: cfg.sess, catalog: cfg.skillCatalog}
	}
	ti := textinput.New()
	ti.Placeholder = "Ask pagent anything... (Enter send · /help commands · Ctrl+T toggle thinking)"
	ti.Focus()
	ti.CharLimit = 8192
	ti.Prompt = "❯ "
	ti.PromptStyle = styleCaret
	// 使用静态光标避免空闲时每 530ms 触发一次整行重绘，防止中文 IME 选词期间预编辑文本抖动。
	_ = ti.Cursor.SetMode(cursor.CursorStatic)

	ri := textinput.New()
	ri.Placeholder = "Optional reason sent to model... (Enter confirm deny · Esc back)"
	ri.CharLimit = 2048
	ri.Prompt = "Reason ❯ "
	ri.PromptStyle = styleWarn
	_ = ri.Cursor.SetMode(cursor.CursorStatic)

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = styleSpin

	m := tuiModel{
		cfg:            cfg,
		input:          ti,
		reasonInput:    ri,
		spinner:        sp,
		state:          stateIdle,
		activeIdx:      -1,
		turnBlockStart: -1,
		historyPos:     -1,
		imeCursor:      &imeCursorState{},
	}

	welcome := fmt.Sprintf("Session %s ready (root: %s · skills: %d · mcp tools: %d).",
		cfg.sess.ID(), cfg.rootDir, len(cfg.skills), cfg.mcpCount)
	welcome += fmt.Sprintf("\nHarness: %s", m.harnessLine())
	if cfg.picker != nil {
		welcome += "\n" + cfg.picker.notice()
	}
	if n := len(cfg.sess.History()); n > 0 {
		welcome += fmt.Sprintf("\n↺ Resumed %d canonical message(s) from %s.", n, cfg.sessionPath)
	}
	welcome += cfg.learner.notice()
	welcome += "\nCommands: /model <spec> · /mode <ask|auto|yolo|readonly> · /search [on|off] · /thinking [off|auto|low|medium|high] · /skills · " + learnHelp + " · /tools · /approvals · /usage · /sessions · /history · /compact · /clear · /reset · /help · /exit"
	m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: welcome})
	return m
}

func (m tuiModel) Init() tea.Cmd {
	return m.spinner.Tick
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeLayout()
		// 窗口宽度变化时清掉缓存 renderer 并重新 glamourize 所有已渲染 block
		m.glamourRenderer = nil
		m.reglamourizeAll()
		m.offerLearning(false)
		m.syncViewport(true)
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case tuiTickElapsed:
		if m.state != stateIdle {
			return m, tickElapsedCmd()
		}
		return m, nil

	case tuiApprovalReqMsg:
		reqCopy := msg
		m.pendingApproval = &reqCopy
		m.denyReasonMode = false
		m.reasonInput.SetValue("")
		m.reasonInput.Blur()
		m.state = stateApproval
		m.statusText = fmt.Sprintf("Approval %d/%d · %s", msg.req.Index, msg.req.Total, msg.req.ToolName)
		m.resizeLayout()
		m.syncViewport(true)
		return m, nil

	case tea.KeyMsg:
		if m.pendingApproval != nil {
			return m.handleApprovalKey(msg)
		}
		if m.pendingLearn != nil {
			return m.handleLearnConfirmKey(msg)
		}
		if m.state == stateModelPicker {
			return m.handleModelPickerKey(msg)
		}
		switch msg.Type {
		case tea.KeyCtrlC:
			if m.state != stateIdle && m.turnCancel != nil {
				m.turnCancel()
				m.statusText = "canceling..."
				return m, nil
			}
			return m, tea.Quit

		case tea.KeyEsc:
			if m.state != stateIdle && m.turnCancel != nil {
				m.turnCancel()
				m.statusText = "canceling..."
				return m, nil
			}
			return m, nil

		case tea.KeyCtrlL:
			m.offerLearning(true)
			return m, nil

		case tea.KeyCtrlT:
			m.hideThinking = !m.hideThinking
			m.syncViewport(false)
			return m, nil

		case tea.KeyShiftTab:
			nextMode := agent.NextApprovalMode(m.cfg.sess.ApprovalMode())
			m.cfg.sess.SetApprovalMode(nextMode)
			m.blocks = append(m.blocks, chatBlock{
				kind: blkInfo,
				text: formatModeSwitchMessage(nextMode),
			})
			m.syncViewport(true)
			return m, nil

		case tea.KeyPgUp, tea.KeyCtrlU:
			m.viewport.HalfPageUp()
			return m, nil

		case tea.KeyPgDown, tea.KeyCtrlD:
			m.viewport.HalfPageDown()
			return m, nil

		case tea.KeyUp:
			if m.state == stateIdle && len(m.cmdHistory) > 0 {
				if m.historyPos < 0 {
					m.historyPos = len(m.cmdHistory) - 1
				} else if m.historyPos > 0 {
					m.historyPos--
				}
				m.input.SetValue(m.cmdHistory[m.historyPos])
				m.input.CursorEnd()
				return m, nil
			}

		case tea.KeyDown:
			if m.state == stateIdle && m.historyPos >= 0 {
				if m.historyPos < len(m.cmdHistory)-1 {
					m.historyPos++
					m.input.SetValue(m.cmdHistory[m.historyPos])
					m.input.CursorEnd()
				} else {
					m.historyPos = -1
					m.input.SetValue("")
				}
				return m, nil
			}

		case tea.KeyEnter:
			if m.state != stateIdle {
				return m, nil
			}
			line := strings.TrimSpace(m.input.Value())
			if line == "" {
				return m, nil
			}
			m.input.SetValue("")
			m.cmdHistory = append(m.cmdHistory, line)
			m.historyPos = -1

			if rawPath, prompt := splitDroppedAttachment(line); rawPath != "" {
				if attachment, err := tool.LoadAttachment(m.cfg.rootDir, rawPath); err == nil {
					return m, m.startAttachmentTurn(attachment, prompt)
				}
			}

			if strings.HasPrefix(line, "/") {
				cmd, quit := m.handleSlashCommand(line)
				m.syncViewport(true)
				if quit {
					return m, tea.Quit
				}
				if cmd != nil {
					return m, cmd
				}
				return m, nil
			}
			return m, m.startTurn(line)
		}

	case tea.MouseMsg:
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		return m, cmd

	case tuiDeltaMsg:
		d := provider.StreamDelta(msg)
		if d.Text != "" {
			atBottom := m.viewport.AtBottom()
			switch d.Kind {
			case provider.DeltaThinking:
				m.state = stateThinking
				m.appendStreamBlock(blkThinking, d.Text)
			case provider.DeltaText:
				m.state = stateStreaming
				m.appendStreamBlock(blkAssistant, d.Text)
			}
			m.syncViewport(atBottom)
		}
		return m, nil

	case tuiEventMsg:
		ev := agent.TurnEvent(msg)
		if ev.Checkpoint != nil {
			if job := m.cfg.learner.schedule(m.cfg.rootCtx, *ev.Checkpoint, nil, "before compaction"); job != nil {
				return m, func() tea.Msg { return job() }
			}
			return m, nil
		}
		atBottom := m.viewport.AtBottom()
		m.handleTurnEvent(ev)
		m.syncViewport(atBottom)
		return m, nil

	case tuiTurnDone:
		m.turnCancel = nil
		m.pendingApproval = nil
		m.denyReasonMode = false
		m.reasonInput.Blur()
		m.input.Focus()
		m.state = stateIdle
		m.statusText = ""
		// 使用本轮第一个流式 block 的索引（由 appendStreamBlock 记录），而非最后一个
		glamourFrom := m.turnBlockStart
		m.activeIdx = -1
		m.activeKind = ""
		m.turnBlockStart = -1

		// 把本轮所有未完成的流式 blkAssistant block 标记为 done
		for i := 0; i < len(m.blocks); i++ {
			if m.blocks[i].kind == blkAssistant && !m.blocks[i].done && !m.blocks[i].glamoured {
				m.blocks[i].done = true
			}
		}
		m.resizeLayout()

		if msg.err != nil {
			m.cfg.learner.observe(nil)
			m.blocks = append(m.blocks, chatBlock{
				kind:    blkAlert,
				title:   "Error",
				text:    msg.err.Error(),
				isError: true,
			})
		} else {
			// 若 Provider 未走流式（例如离线 Mock），补齐正文显示
			if msg.res.Answer != "" && !m.lastBlockHasAssistantText() {
				m.blocks = append(m.blocks, chatBlock{
					kind: blkAssistant,
					text: msg.res.Answer,
					done: true,
				})
			}
			m.blocks = append(m.blocks, chatBlock{
				kind: blkFooter,
				text: formatTurnFooterText(m.cfg.sess.Provider(), msg.res),
			})
		}
		// 把本轮所有已完成的 blkAssistant block 渲染为 glamour Markdown
		if glamourFrom < 0 {
			glamourFrom = 0
		}
		m.glamourizeBlocks(glamourFrom)
		m.syncViewport(true)
		if msg.err != nil && msg.res.Interrupted {
			if job := m.cfg.learner.schedule(m.cfg.rootCtx, m.cfg.sess.LearningSnapshot(), nil, "provider interruption"); job != nil {
				return m, func() tea.Msg { return job() }
			}
		}
		if msg.err == nil {
			if line := m.cfg.learner.observe(&msg.res); line != "" {
				m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: line})
				m.syncViewport(true)
			}
			if job := m.cfg.learner.automatic(m.cfg.rootCtx, &msg.res); job != nil {
				return m, func() tea.Msg { return job() }
			}
		}
		m.offerLearning(false)
		return m, nil

	case autoResult:
		if text := m.cfg.learner.receive(msg); text != "" {
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: text})
			m.syncViewport(m.viewport.AtBottom())
			if job := m.cfg.learner.nextAutomatic(m.cfg.rootCtx); job != nil {
				return m, func() tea.Msg { return job() }
			}
			m.offerLearning(false)
		}
		return m, nil

	case tuiCompactDone:
		m.turnCancel = nil
		m.state = stateIdle
		m.statusText = ""
		if msg.err != nil {
			m.blocks = append(m.blocks, chatBlock{
				kind:    blkAlert,
				title:   "Compact Failed",
				text:    msg.err.Error(),
				isError: true,
			})
		} else if !msg.res.Compacted {
			m.blocks = append(m.blocks, chatBlock{
				kind: blkInfo,
				text: "Nothing to compact yet (need at least 2 user turns).",
			})
		} else {
			m.blocks = append(m.blocks, chatBlock{
				kind:  blkAlert,
				title: "🗜 Compacted",
				text:  fmt.Sprintf("Folded %d message(s) into summary (%d chars) -> active history now %d message(s).", msg.res.DroppedCount, len(msg.res.Summary), len(m.cfg.sess.History())),
			})
		}
		m.syncViewport(true)
		m.offerLearning(false)
		return m, nil

	case tuiLearnDone:
		m.turnCancel = nil
		if msg.mode != "" {
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: learnUsage(learnResult{effectSummary: msg.effectSummary, usage: msg.usage, mode: msg.mode, retryLimit: msg.retryLimit})})
		}
		if msg.err != nil {
			m.state = stateIdle
			m.statusText = ""
			m.blocks = append(m.blocks, chatBlock{
				kind:    blkAlert,
				title:   "Learn Failed",
				text:    msg.err.Error(),
				isError: true,
			})
			m.syncViewport(true)
			return m, nil
		}
		if msg.prop == nil || msg.prop.Action == "skip" {
			m.state = stateIdle
			m.statusText = ""
			reason := "no reusable procedure detected"
			if msg.prop != nil && msg.prop.SkipReason != "" {
				reason = msg.prop.SkipReason
			}
			m.blocks = append(m.blocks, chatBlock{
				kind: blkInfo,
				text: "Skipped /learn: " + reason,
			})
			m.syncViewport(true)
			return m, nil
		}
		if msg.prop.Blocked != "" {
			m.state = stateIdle
			m.statusText = ""
			m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Learning conflict · skill unchanged", text: learn.FormatPreview(msg.prop, "")})
			m.syncViewport(true)
			return m, nil
		}
		m.showLearnPreview(msg.prop, false)
		return m, nil
	}

	if m.state == stateIdle {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.offerLearning(false)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return m, tea.Batch(cmds...)
}

func (m tuiModel) View() string {
	if !m.ready {
		m.imeCursor.Set(1, 1, false)
		return "\n  Initializing pagent TUI..."
	}

	header := m.renderHeader()
	vpView := m.viewport.View()
	bottomPanel := m.renderBottomPanel()
	status := m.renderStatusBar()

	view := lipgloss.JoinVertical(lipgloss.Left,
		header,
		vpView,
		bottomPanel,
		status,
	)

	col, row := m.imeCursorCoords(header, vpView, bottomPanel, view)
	m.imeCursor.Set(col, row, true)
	return view
}

// handleApprovalKey 处理 HITL 审批卡片处于激活状态时的按键交互（支持 Y/A/N/R 拒绝理由与滚屏）。
func (m tuiModel) handleApprovalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	req := m.pendingApproval.req

	if m.denyReasonMode {
		switch msg.Type {
		case tea.KeyCtrlC:
			m.cancelApprovalTurn()
			return m, nil
		case tea.KeyEsc:
			m.denyReasonMode = false
			m.reasonInput.Blur()
			m.resizeLayout()
			return m, nil
		case tea.KeyEnter:
			reason := strings.TrimSpace(m.reasonInput.Value())
			m.resolveApproval(agent.ApprovalResponse{
				Decision: agent.ApprovalDeny,
				Reason:   reason,
			})
			return m, nil
		}
		var cmd tea.Cmd
		m.reasonInput, cmd = m.reasonInput.Update(msg)
		return m, cmd
	}

	switch msg.Type {
	case tea.KeyCtrlC, tea.KeyEsc:
		m.cancelApprovalTurn()
		return m, nil
	case tea.KeyPgUp, tea.KeyCtrlU:
		m.viewport.HalfPageUp()
		return m, nil
	case tea.KeyPgDown, tea.KeyCtrlD:
		m.viewport.HalfPageDown()
		return m, nil
	case tea.KeyCtrlT:
		m.hideThinking = !m.hideThinking
		m.syncViewport(false)
		return m, nil
	case tea.KeyEnter:
		m.resolveApproval(agent.ApprovalResponse{Decision: agent.ApprovalAllowOnce})
		return m, nil
	}

	if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 {
		switch strings.ToLower(string(msg.Runes)) {
		case "y":
			m.resolveApproval(agent.ApprovalResponse{Decision: agent.ApprovalAllowOnce})
			return m, nil
		case "a":
			if req.CanAllowSession && req.ScopeKey != "" {
				m.resolveApproval(agent.ApprovalResponse{Decision: agent.ApprovalAllowSession})
				return m, nil
			}
		case "n":
			m.resolveApproval(agent.ApprovalResponse{Decision: agent.ApprovalDeny})
			return m, nil
		case "r":
			m.denyReasonMode = true
			m.reasonInput.SetValue("")
			m.reasonInput.Focus()
			m.resizeLayout()
			return m, nil
		}
	}
	return m, nil
}

func (m *tuiModel) resolveApproval(resp agent.ApprovalResponse) {
	if m.pendingApproval == nil {
		return
	}
	pending := m.pendingApproval
	m.pendingApproval = nil
	m.denyReasonMode = false
	m.reasonInput.SetValue("")
	m.reasonInput.Blur()
	m.state = stateTools
	m.statusText = fmt.Sprintf("Step %d · %s (%s)", pending.req.Step, pending.req.ToolName, resp.Decision)
	m.resizeLayout()

	// 非阻塞写入缓冲大小为 1 的通道，唤醒后台 RunTurn。
	select {
	case pending.replyCh <- resp:
	default:
	}
}

func (m *tuiModel) cancelApprovalTurn() {
	m.pendingApproval = nil
	m.denyReasonMode = false
	m.reasonInput.SetValue("")
	m.reasonInput.Blur()
	if m.turnCancel != nil {
		m.turnCancel()
	}
	m.statusText = "canceling..."
	m.resizeLayout()
}

// imeCursorCoords 计算当前活跃输入框光标在终端屏幕中的 1-based (col, row) 坐标。
// 无论是底部主输入框还是审批卡片底部的拒绝理由输入框，均统一计算精确行/列以支持中文 IME。
func (m tuiModel) imeCursorCoords(header, vpView, bottomPanel, fullView string) (col, row int) {
	activeInput := m.input
	if m.pendingApproval != nil && m.denyReasonMode {
		activeInput = m.reasonInput
	}

	// CUP 坐标从 1 开始；当前输入框正文行始终位于 bottomPanel 下边框上方一行。
	bottomH := max(3, lipgloss.Height(bottomPanel))
	row = lipgloss.Height(header) + lipgloss.Height(vpView) + bottomH - 1
	if totalLines := lipgloss.Height(fullView); m.height > 0 && totalLines > m.height {
		row -= totalLines - m.height
	}
	if row < 1 {
		row = 1
	}
	if m.height > 0 && row > m.height {
		row = m.height
	}

	// 输入框左侧包含：左边框(1) + 左内边距(1) + Prompt 宽度；
	// 1-based 列号 = 1 + 1 + 1 + PromptWidth + 可见前缀宽度。
	value := []rune(activeInput.Value())
	pos := activeInput.Position()
	if pos < 0 {
		pos = 0
	}
	if pos > len(value) {
		pos = len(value)
	}
	prefix := value[:pos]
	maxPrefixW := activeInput.Width
	if maxPrefixW <= 0 {
		maxPrefixW = max(12, m.width-7)
	}
	for len(prefix) > 0 && lipgloss.Width(string(prefix)) > maxPrefixW {
		prefix = prefix[1:]
	}
	col = 3 + lipgloss.Width(activeInput.Prompt) + lipgloss.Width(string(prefix))
	if col < 1 {
		col = 1
	}
	if maxCol := m.width - 2; maxCol >= 1 && col > maxCol {
		col = maxCol
	}
	return col, row
}

func (m *tuiModel) resizeLayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	// tuiInputBox 外宽为 m.width（Width(m.width-2) + 左右边框 2），内部扣除左右 Padding(0,1) 后
	// 可用内容宽为 m.width-4。bubbles/textinput 渲染宽度 = Prompt + input.Width + 尾部光标占位(1)，
	// 因此将 input.Width 设为 innerContentWidth - PromptWidth - 1，确保永不折行。
	innerContentW := max(20, m.width-2) - 2
	m.input.Width = max(12, innerContentW-lipgloss.Width(m.input.Prompt)-1)
	m.reasonInput.Width = max(12, innerContentW-lipgloss.Width(m.reasonInput.Prompt)-1)

	// 动态计算顶栏与底部面板高度（窄屏顶栏折行、审批/学习/模型选择卡片展开时自动收缩 viewport，
	// 避免顶栏被裁切及 IME 光标行偏移）。
	headerH := max(3, lipgloss.Height(m.renderHeader()))
	bottomH := 3
	if m.pendingApproval != nil {
		bottomH = max(3, lipgloss.Height(m.renderApprovalCard()))
	} else if m.pendingLearn != nil {
		bottomH = max(3, lipgloss.Height(m.renderLearnCard()))
	} else if m.state == stateModelPicker {
		bottomH = max(3, lipgloss.Height(m.renderModelPicker()))
	}
	// Header(headerH) + Bottom(bottomH) + Status(1)
	vpHeight := max(3, m.height-headerH-1-bottomH)
	vpWidth := max(20, m.width)

	if !m.ready {
		m.viewport = viewport.New(vpWidth, vpHeight)
		m.ready = true
	} else {
		m.viewport.Width = vpWidth
		m.viewport.Height = vpHeight
	}
}

// splitDroppedAttachment 解析终端拖入的文件路径（兼容单/双引号及 macOS 反斜杠空格转义），
// 同时支持在路径后紧跟自然语言提问，例如："/Users/a/Screenshot\ 2026.png 帮我分析这个报错"。
func splitDroppedAttachment(line string) (path string, prompt string) {
	s := strings.TrimSpace(line)
	if s == "" {
		return "", ""
	}
	if s[0] == '\'' || s[0] == '"' {
		quote := s[0]
		if end := strings.IndexByte(s[1:], quote); end >= 0 {
			return s[1 : 1+end], strings.TrimSpace(s[2+end:])
		}
	}
	var b strings.Builder
	escaped := false
	splitAt := len(s)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			b.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == ' ' || ch == '\t' {
			splitAt = i
			break
		}
		b.WriteByte(ch)
	}
	if escaped {
		b.WriteByte('\\')
	}
	return b.String(), strings.TrimSpace(s[splitAt:])
}

func (m *tuiModel) startAttachmentTurn(attachment provider.Attachment, prompt string) tea.Cmd {
	if prompt == "" {
		prompt = "Please inspect the attached file."
	}
	label := "📎 " + attachment.Filename
	if prompt != "Please inspect the attached file." {
		label += " — " + prompt
	}
	m.blocks = append(m.blocks, chatBlock{kind: blkUser, text: label})
	m.activeIdx, m.activeKind = -1, ""
	m.state = stateThinking
	m.opStartedAt = time.Now()
	m.statusText = fmt.Sprintf("Calling %s (%s)...", m.cfg.sess.Provider().Name(), m.cfg.sess.Provider().Model())
	m.syncViewport(true)
	turnCtx, cancel := context.WithCancel(m.cfg.rootCtx)
	m.turnCancel = cancel
	sess := m.cfg.sess
	runCmd := func() tea.Msg {
		defer cancel()
		res, err := sess.RunTurnWithAttachments(turnCtx, provider.Message{
			Role:        provider.RoleUser,
			Content:     prompt,
			Attachments: []provider.Attachment{attachment},
		})
		return tuiTurnDone{res: res, err: err}
	}
	return tea.Batch(runCmd, tickElapsedCmd())
}

func (m *tuiModel) startTurn(userInput string) tea.Cmd {
	m.blocks = append(m.blocks, chatBlock{kind: blkUser, text: userInput})
	m.activeIdx = -1
	m.activeKind = ""
	m.state = stateThinking
	m.opStartedAt = time.Now()
	m.statusText = fmt.Sprintf("Calling %s (%s)...", m.cfg.sess.Provider().Name(), m.cfg.sess.Provider().Model())
	m.syncViewport(true)

	turnCtx, cancel := context.WithCancel(m.cfg.rootCtx)
	m.turnCancel = cancel
	sess := m.cfg.sess

	runCmd := func() tea.Msg {
		defer cancel()
		res, err := sess.RunTurn(turnCtx, userInput)
		return tuiTurnDone{res: res, err: err}
	}
	return tea.Batch(runCmd, tickElapsedCmd())
}

func (m *tuiModel) startCompact() tea.Cmd {
	m.state = stateCompacting
	m.opStartedAt = time.Now()
	m.statusText = "Compacting earlier conversation turns..."
	m.syncViewport(true)

	compactCtx, cancel := context.WithCancel(m.cfg.rootCtx)
	m.turnCancel = cancel
	sess := m.cfg.sess

	runCmd := func() tea.Msg {
		defer cancel()
		res, err := sess.Compact(compactCtx)
		return tuiCompactDone{res: res, err: err}
	}
	if job := m.cfg.learner.automatic(m.cfg.rootCtx, nil); job != nil {
		return tea.Batch(runCmd, tickElapsedCmd(), func() tea.Msg { return job() })
	}
	return tea.Batch(runCmd, tickElapsedCmd())
}

func (m *tuiModel) startLearn(guidance string) tea.Cmd {
	m.state = stateLearning
	m.opStartedAt = time.Now()
	m.statusText = "Distilling reusable skill (/learn)..."
	m.syncViewport(true)

	learnCtx, cancel := context.WithCancel(m.cfg.rootCtx)
	m.turnCancel = cancel
	job, text, err := m.cfg.learner.command(learnCtx, guidance, m.cfg.learnSkillsDir, m.cfg.learnedCasesDir)
	if job == nil {
		cancel()
		m.turnCancel = nil
		m.state = stateIdle
		m.statusText = ""
		if err != nil {
			text = err.Error()
		}
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: text})
		m.syncViewport(true)
		return nil
	}
	if text != "" {
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: text})
	}
	runCmd := func() tea.Msg {
		defer cancel()
		r := job()
		return tuiLearnDone{effectSummary: r.effectSummary, prop: r.prop, usage: r.usage, err: r.err, mode: r.mode, retryLimit: r.retryLimit}
	}
	return tea.Batch(runCmd, tickElapsedCmd())
}

// Leave an active turn, approval, picker or partially composed prompt alone.
// Ctrl+L explicitly opens a deferred draft without consuming the input.
func (m *tuiModel) offerLearning(explicit bool) {
	l := m.cfg.learner
	if l == nil || l.cancel != nil || l.ready == nil || l.ready.Blocked != "" || m.state != stateIdle || m.pendingApproval != nil || m.pendingLearn != nil {
		return
	}
	if !explicit && (!l.offer || m.input.Value() != "") {
		return
	}
	l.offer = false
	m.showLearnPreview(l.ready, true)
}

func (m *tuiModel) showLearnPreview(prop *learn.Proposal, auto bool) {
	m.autoConfirm = auto
	m.pendingLearn = prop
	m.state = stateLearnConfirm
	m.statusText = fmt.Sprintf("Confirm /learn · %s (%s)", prop.SkillName, prop.Action)
	m.input.Blur()
	targetPath := previewTarget(m.cfg.learnSkillsDir, prop)
	m.blocks = append(m.blocks, chatBlock{
		kind:  blkAlert,
		title: fmt.Sprintf("📚 /learn Proposal: %s (%s)", prop.SkillName, strings.ToUpper(prop.Action)),
		text:  learn.FormatPreview(prop, targetPath),
	})
	m.resizeLayout()
	m.syncViewport(true)
}

func (m tuiModel) handleLearnConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	prop := m.pendingLearn
	if msg.Paste {
		return m, nil
	}
	closeLearn := func() {
		m.autoConfirm = false
		m.pendingLearn = nil
		m.state = stateIdle
		m.statusText = ""
		m.input.Focus()
		m.resizeLayout()
	}

	switch msg.Type {
	case tea.KeyCtrlC, tea.KeyEsc:
		closeLearn()
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: m.cfg.learner.previewClosed(prop)})
		m.syncViewport(true)
		return m, nil
	case tea.KeyPgUp, tea.KeyCtrlU:
		m.viewport.HalfPageUp()
		return m, nil
	case tea.KeyPgDown, tea.KeyCtrlD:
		m.viewport.HalfPageDown()
		return m, nil
	case tea.KeyEnter:
		// Enter may be queued for a chat message when a background result arrives.
		if m.autoConfirm {
			return m, nil
		}
		return m.commitPendingLearn(prop)
	}
	if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 {
		switch strings.ToLower(string(msg.Runes)) {
		case "y":
			return m.commitPendingLearn(prop)
		case "n":
			closeLearn()
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: m.cfg.learner.previewClosed(prop)})
			m.syncViewport(true)
			return m, nil
		}
	}
	return m, nil
}

func (m tuiModel) commitPendingLearn(prop *learn.Proposal) (tea.Model, tea.Cmd) {
	m.autoConfirm = false
	m.pendingLearn = nil
	m.state = stateIdle
	m.statusText = ""
	m.input.Focus()
	m.resizeLayout()

	res, err := learn.Apply(m.cfg.learnSkillsDir, m.cfg.learnedCasesDir, prop)
	if err != nil {
		m.blocks = append(m.blocks, chatBlock{
			kind:    blkAlert,
			title:   "Save Skill Failed",
			text:    err.Error(),
			isError: true,
		})
		m.syncViewport(true)
		return m, nil
	}

	if err := m.cfg.learner.tagApplied(prop, res); err != nil {
		m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Skill saved · curation warning", text: err.Error()})
	}
	if err := m.cfg.learner.afterApproval(prop, res); err != nil {
		m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Checkpoint cleanup", text: err.Error()})
	}
	if refreshed, rerr := discoverAllSkills(m.cfg.rootDir, m.cfg.skillsFlag, m.cfg.learnSkillsDir); rerr == nil {
		refreshSkills(m.cfg.sess, m.cfg.skillCatalog, m.cfg.basePrompt, refreshed, prop)
		m.cfg.skills = refreshed
		if m.cfg.skillCatalog != nil {
			m.cfg.skills = m.cfg.skillCatalog.List()
		}
	} else {
		m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Skill saved but index refresh failed", text: rerr.Error(), isError: true})
		m.syncViewport(true)
		return m, nil
	}

	savedMsg := fmt.Sprintf("✓ %s · %s v%d · index refreshed · /learn --history %s", prop.Action, prop.SkillName, res.Version, prop.SkillName)
	if res.CasePath != "" {
		savedMsg += fmt.Sprintf("\n  Abstract regression pattern -> %s", res.CasePath)
	}
	m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: savedMsg + m.cfg.learner.remainingIssue()})
	m.offerLearning(false)
	m.syncViewport(true)
	return m, nil
}

func (m tuiModel) renderLearnCard() string {
	prop := m.pendingLearn
	innerW := max(20, m.width-4)
	targetPath := previewTarget(m.cfg.learnSkillsDir, prop)
	var lines []string
	lines = append(lines, fmt.Sprintf("%s  %s  %s",
		badgeApproval.Render("📚 /LEARN"),
		styleToolName.Render(prop.SkillName),
		styleDim.Render(strings.ToUpper(prop.Action)+" -> "+truncateRunes(targetPath, max(20, innerW-28))),
	))
	if prop.ExistingLines > 0 {
		lines = append(lines, styleInfo.Render(fmt.Sprintf(
			"Diff: +%d / -%d lines (existing %d -> new %d lines)",
			prop.LinesAdded, prop.LinesRemoved, prop.ExistingLines, prop.NewLines,
		)))
	}
	for _, w := range prop.Warnings {
		lines = append(lines, styleWarn.Render("⚠ "+truncateRunes(w, max(20, innerW-4))))
	}
	yes, no := "[Y]/Enter", "cancel"
	if m.autoConfirm {
		yes, no = "[Y]", "later"
	}
	actions := strings.Join([]string{
		styleOK.Render(yes) + " confirm " + prop.Action,
		styleErr.Render("[N]/Esc") + " " + no,
		styleDim.Render("PgUp/Dn scroll full preview above"),
	}, "  ·  ")
	lines = append(lines, actions)
	return tuiApprovalBox.Width(max(20, m.width-2)).Render(strings.Join(lines, "\n"))
}

func (m *tuiModel) handleSlashCommand(line string) (tea.Cmd, bool) {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])

	switch cmd {
	case "/exit", "/quit":
		return nil, true
	case "/clear":
		m.blocks = []chatBlock{{kind: blkInfo, text: "Viewport cleared (session history preserved)."}}
		m.activeIdx = -1
		m.activeKind = ""
	case "/reset":
		if err := m.cfg.learner.forgetReview(); err != nil {
			m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Reset failed", text: err.Error()})
			break
		}
		m.cfg.learner.clear()
		m.cfg.sess.Reset()
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: "✓ Conversation history and session approval allowlist cleared."})
	case "/help":
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: strings.Join([]string{
				"Slash Commands:",
				"  /model <spec>      Hot-switch provider (responses, chat, claude, gemini, provider:model)",
				"  /mode <mode>       Switch approval mode: ask | auto | yolo (accept all) | readonly (plan)",
				"  /search [on|off]   Toggle provider-native web search (responses / claude only)",
				"  /skills            Show discovered progressive-disclosure skills",
				learnHelp,
				"  /tools             Show registered local + MCP tools with risk level in Prefix-Cache order",
				"  /approvals [clear] Inspect or revoke AllowSession approval rules",
				"  /usage             Show step, turn and session cache hits & token usage",
				"  /sessions [n|id]   List or resume saved sessions for this workspace",
				"  /history           Inspect canonical message history & ProviderMeta",
				"  /compact           Summarize earlier turns to shrink context window",
				"  /clear             Clear screen display only",
				"  /reset             Clear session history & session approvals",
				"  /exit              Quit cleanly",
				"Keybindings: Enter send · Shift+Tab cycle approval mode · Esc cancel turn · Ctrl+T toggle thinking · PgUp/PgDn scroll · ↑/↓ history",
				"Approval Card: [Y]/Enter allow once · [A] allow session · [N] deny · [R] deny with reason · Esc cancel turn",
			}, "\n"),
		})
	case "/search":
		if len(fields) >= 2 {
			on, err := parseOnOff(fields[1])
			if err != nil {
				m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Invalid Value", text: err.Error(), isError: true})
				return nil, false
			}
			m.cfg.sess.SetWebSearch(on)
		}
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: webSearchStatus(m.cfg.sess)})
	case "/thinking":
		if len(fields) >= 2 {
			level := parseThinkingLevel(fields[1])
			m.cfg.sess.SetThinkingLevel(level)
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: fmt.Sprintf("🧠 Thinking level set to %q", level)})
		} else {
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: fmt.Sprintf(
				"Current thinking level: %q\nUsage: /thinking <off|auto|low|medium|high>",
				m.cfg.sess.ThinkingLevel())})
		}
	case "/mode":
		if len(fields) < 2 {
			m.blocks = append(m.blocks, chatBlock{
				kind: blkInfo,
				text: fmt.Sprintf("Current approval mode: %s\nUsage: /mode <ask|auto|yolo|readonly> (aliases: all -> yolo, plan -> readonly; or press Shift+Tab)",
					m.cfg.sess.ApprovalMode()),
			})
			return nil, false
		}
		nextMode, err := agent.ParseApprovalMode(fields[1])
		if err != nil {
			m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Invalid Mode", text: err.Error(), isError: true})
			return nil, false
		}
		m.cfg.sess.SetApprovalMode(nextMode)
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: formatModeSwitchMessage(nextMode),
		})
	case "/model":
		if len(fields) < 2 {
			m.openModelPicker()
			return nil, false
		}
		nextP, err := provider.NewFromSpec(m.cfg.rootCtx, fields[1], m.cfg.envCfg)
		if err != nil {
			m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Switch Failed", text: err.Error(), isError: true})
			return nil, false
		}
		_ = m.cfg.sess.SwitchProvider(nextP)
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: fmt.Sprintf("✓ Switched to %s (%s) — canonical history (%d msgs) preserved.",
				nextP.Name(), nextP.Model(), len(m.cfg.sess.History())),
		})
	case "/skills":
		if len(m.cfg.skills) == 0 {
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: "(no skills discovered)"})
		} else {
			var lines []string
			lines = append(lines, "Discovered Skills (Progressive Disclosure):")
			for _, s := range m.cfg.skills {
				lines = append(lines, fmt.Sprintf("  • %-12s (%s): %s", s.Name, skillLabel(s), s.Description))
			}
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: strings.Join(lines, "\n")})
		}
	case "/tools":
		var lines []string
		lines = append(lines, "Registered Tools (Prefix-Cache Stable Order):")
		for i, name := range m.cfg.reg.Names() {
			def, _ := m.cfg.reg.Get(name)
			lines = append(lines, fmt.Sprintf("  [%d] %-26s [%-11s] %s", i, def.Name, def.EffectiveRisk(), def.Description))
		}
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: strings.Join(lines, "\n")})
	case "/approvals":
		if len(fields) >= 2 && strings.ToLower(fields[1]) == "clear" {
			m.cfg.sess.ResetApprovals()
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: "✓ Cleared session approval allowlist."})
		} else if allows := m.cfg.sess.SessionApprovals(); len(allows) == 0 {
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: "Session approval allowlist is empty. (Use [A] on a safe tool/command to allow for this session.)"})
		} else {
			m.blocks = append(m.blocks, chatBlock{
				kind: blkInfo,
				text: "Session Approvals (run '/approvals clear' to revoke):\n  • " + strings.Join(allows, "\n  • "),
			})
		}
	case "/usage":
		report := formatUsageReport(m.cfg.sess.UsageSnapshot())
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: report + "\nHarness  " + m.harnessLine(),
		})
	case "/sessions":
		msg, switched, err := m.cfg.picker.command(m.cfg.sess, fields[1:])
		if err != nil {
			m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Sessions", text: err.Error(), isError: true})
			break
		}
		if switched {
			m.cfg.learner.clear()
			m.cfg.learner.restoreRecent()
			msg += m.cfg.learner.notice()
			m.blocks = nil
			m.activeIdx, m.turnBlockStart, m.historyPos = -1, -1, -1
			m.activeKind = ""
			m.cmdHistory = nil
			m.statusText = ""
		}
		m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: msg})
		if switched {
			m.offerLearning(false)
		}
	case "/history":
		h := m.cfg.sess.History()
		if len(h) == 0 {
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: "(empty history)"})
		} else {
			var lines []string
			lines = append(lines, fmt.Sprintf("Canonical History (%d messages):", len(h)))
			for i, msg := range h {
				meta := ""
				if msg.ProviderMeta != nil {
					meta = " [" + msg.ProviderMeta.Provider + "/" + msg.ProviderMeta.Model
					if msg.ProviderMeta.ResponseID != "" {
						meta += " resp=" + truncateRunes(msg.ProviderMeta.ResponseID, 14)
					}
					meta += "]"
				}
				preview := truncateRunes(strings.ReplaceAll(msg.Content, "\n", " "), 50)
				lines = append(lines, fmt.Sprintf("  [%d] %-9s%s calls=%d res=%d %q",
					i, msg.Role, meta, len(msg.ToolCalls), len(msg.ToolResults), preview))
			}
			m.blocks = append(m.blocks, chatBlock{kind: blkInfo, text: strings.Join(lines, "\n")})
		}
	case "/compact":
		return m.startCompact(), false
	case "/learn":
		guidance := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
		return m.startLearn(guidance), false
	default:
		m.blocks = append(m.blocks, chatBlock{
			kind:    blkAlert,
			title:   "Unknown Command",
			text:    fmt.Sprintf("%q — type /help for available commands.", cmd),
			isError: true,
		})
	}
	return nil, false
}

func (m *tuiModel) handleTurnEvent(ev agent.TurnEvent) {
	switch ev.Kind {
	case "step_start":
		m.activeIdx = -1
		m.activeKind = ""
		m.state = stateThinking
		label := ev.Provider
		if ev.Message == agent.EvidenceReviewLabel {
			label = ev.Message
		}
		m.statusText = fmt.Sprintf("Step %d · %s (%s)", ev.Step, label, ev.Model)

	case "step_done":
		m.activeIdx = -1
		m.activeKind = ""

	case "tool_calls":
		m.activeIdx = -1
		m.activeKind = ""
		m.state = stateTools
		m.statusText = fmt.Sprintf("Step %d · Running %d tool(s) in parallel...", ev.Step, len(ev.Tools))
		m.blocks = append(m.blocks, chatBlock{
			kind:  blkTools,
			step:  ev.Step,
			tools: ev.Tools,
			done:  false,
		})

	case "tool_done":
		// 更新最近一个未完成的 tool block，原地切换为完成态（✓ / ✗ / ⊘ + 耗时）
		for i := len(m.blocks) - 1; i >= 0; i-- {
			if m.blocks[i].kind == blkTools && !m.blocks[i].done {
				m.blocks[i].tools = ev.Tools
				m.blocks[i].done = true
				m.blocks[i].duration = ev.Duration
				break
			}
		}

	case "tool_approved":
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: ev.Message,
		})

	case "guard_stop":
		m.activeIdx = -1
		m.activeKind = ""
		m.blocks = append(m.blocks, chatBlock{
			kind:  blkAlert,
			title: "⚡ Guard Stop",
			text:  ev.Message,
		})

	case "compact_warning":
		m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Auto-compaction", text: ev.Message, isError: true})
	case "compacted":
		m.blocks = append(m.blocks, chatBlock{
			kind:  blkAlert,
			title: "🗜 Auto-Compacted",
			text:  ev.Message,
		})

	case "continue":
		m.statusText = fmt.Sprintf("Step %d · %s", ev.Step, ev.Message)
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: "↪ " + ev.Message,
		})
	}
}

// renderMarkdown 在 turn 完成后把 Markdown 文本渲染为终端富文本。
// 使用 WithStandardStyle(DarkStyle) 而非 WithAutoStyle，避免 OSC 11 终端颜色查询（默认 5s 超时会阻塞输入）。
// 按宽度缓存 renderer：宽度不变时复用，避免每次重建；渲染失败降级为原文。
func (m *tuiModel) renderMarkdown(text string) string {
	width := max(40, m.viewport.Width-4)
	if m.glamourRenderer == nil || m.glamourWidth != width {
		r, err := glamour.NewTermRenderer(
			glamour.WithStandardStyle("dark"),
			glamour.WithWordWrap(width),
		)
		if err != nil {
			return text
		}
		m.glamourRenderer = r
		m.glamourWidth = width
	}
	out, err := m.glamourRenderer.Render(text)
	if err != nil {
		return text
	}
	return strings.TrimRight(out, "\n")
}

// glamourizeBlocks 把 fromIdx 起所有已完成未渲染的 blkAssistant block 原地替换为 glamour 渲染结果。
// 渲染前先把原始 Markdown 存入 rawMd，供窗口缩放时重渲使用。
func (m *tuiModel) glamourizeBlocks(fromIdx int) {
	for i := fromIdx; i < len(m.blocks); i++ {
		b := &m.blocks[i]
		if b.kind == blkAssistant && b.done && !b.glamoured && strings.TrimSpace(b.text) != "" {
			b.rawMd = b.text // 保存原始 Markdown，text 即将被覆盖
			b.text = m.renderMarkdown(b.rawMd)
			b.glamoured = true
		}
	}
}

// reglamourizeAll 在窗口宽度变化时从原始 rawMd 重新渲染所有已 glamour 的 block，避免对已含 ANSI 码的 text 二次渲染。
func (m *tuiModel) reglamourizeAll() {
	for i := range m.blocks {
		b := &m.blocks[i]
		if b.glamoured && strings.TrimSpace(b.rawMd) != "" {
			b.text = m.renderMarkdown(b.rawMd)
			// glamoured 保持 true，不清标记
		}
	}
}

func (m *tuiModel) appendStreamBlock(kind blockKind, chunk string) {
	if m.activeIdx >= 0 && m.activeKind == kind && m.activeIdx < len(m.blocks) {
		m.blocks[m.activeIdx].text += chunk
		return
	}
	m.blocks = append(m.blocks, chatBlock{kind: kind, text: chunk})
	m.activeIdx = len(m.blocks) - 1
	m.activeKind = kind
	// 记录本轮第一个流式 block 的起始位置，供 tuiTurnDone 时 glamourize 使用
	if m.turnBlockStart < 0 {
		m.turnBlockStart = m.activeIdx
	}
}

func (m *tuiModel) lastBlockHasAssistantText() bool {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].kind == blkUser {
			return false
		}
		if m.blocks[i].kind == blkAssistant && strings.TrimSpace(m.blocks[i].text) != "" {
			return true
		}
	}
	return false
}

func (m *tuiModel) syncViewport(scrollToBottom bool) {
	if !m.ready {
		return
	}
	wrapWidth := max(24, m.viewport.Width-4)
	var rendered []string
	for _, b := range m.blocks {
		rendered = append(rendered, m.renderBlock(b, wrapWidth))
	}
	m.viewport.SetContent(strings.Join(rendered, "\n\n"))
	if scrollToBottom {
		m.viewport.GotoBottom()
	}
}

func (m tuiModel) renderHeader() string {
	p := m.cfg.sess.Provider()
	var stateBadge string
	switch m.state {
	case stateIdle:
		stateBadge = badgeIdle.Render("● IDLE")
	case stateThinking:
		stateBadge = badgeThink.Render(m.spinner.View() + " THINKING")
	case stateStreaming:
		stateBadge = badgeIdle.Render(m.spinner.View() + " STREAMING")
	case stateApproval:
		stateBadge = badgeApproval.Render("⚠ APPROVAL")
	case stateTools:
		stateBadge = badgeTools.Render(m.spinner.View() + " TOOLS")
	case stateCompacting:
		stateBadge = badgeBusy.Render(m.spinner.View() + " COMPACTING")
	case stateLearning:
		stateBadge = badgeBusy.Render(m.spinner.View() + " LEARNING")
	case stateLearnConfirm:
		stateBadge = badgeApproval.Render("📚 CONFIRM LEARN")
	case stateModelPicker:
		stateBadge = badgeApproval.Render("⚙ PICK MODEL")
	}

	left := fmt.Sprintf("%s  %s  %s  %s",
		styleBrand.Render("pagent"),
		stylePill.Render(fmt.Sprintf("%s · %s", p.Name(), p.Model())),
		renderModeBadge(m.cfg.sess.ApprovalMode()),
		stateBadge,
	)
	right := styleDim.Render(fmt.Sprintf("%sskills:%d · mcp:%d · msgs:%d",
		webSearchBadge(m.cfg.sess), len(m.cfg.skills), m.cfg.mcpCount, len(m.cfg.sess.History())))

	innerW := max(20, m.width-4)
	gap := max(2, innerW-lipgloss.Width(left)-lipgloss.Width(right))
	line := left + strings.Repeat(" ", gap) + right
	return tuiHeaderBox.Width(max(20, m.width-2)).Render(line)
}

// openModelPicker 构建 provider+model 预设列表并进入选择状态（当前模型排在首位并预选中）。
func (m *tuiModel) openModelPicker() {
	cur := m.cfg.sess.Provider()
	env := m.cfg.envCfg
	var items []modelPickerItem
	for _, kind := range []string{"responses", "chat", "claude", "gemini"} {
		items = append(items, modelPickerItem{spec: kind, proto: kind, model: env.DefaultModel(kind)})
	}
	if model := env.OpenAIChatModel; env.ResponsesViaChat(model) {
		items = append(items, modelPickerItem{spec: "responses:" + model, proto: "responses", model: model})
	}
	cursor := 0
	for i, it := range items {
		if (it.proto == strings.TrimPrefix(cur.Name(), "openai_") || it.proto == "claude" && cur.Name() == "anthropic") && it.model == cur.Model() {
			cursor = i
		}
	}
	m.modelPickerItems = items
	m.modelPickerCursor = cursor
	m.state = stateModelPicker
	m.statusText = "Pick provider & model (↑/↓ select · Enter switch · Esc cancel)"
	m.input.Blur()
	m.resizeLayout()
}

// closeModelPicker 退出选择状态并恢复输入框焦点。
func (m *tuiModel) closeModelPicker() {
	m.state = stateIdle
	m.modelPickerItems = nil
	m.statusText = ""
	m.input.Focus()
	m.resizeLayout()
	m.offerLearning(false)
}

// handleModelPickerKey 处理模型选择列表激活时的按键交互。
func (m tuiModel) handleModelPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC, tea.KeyEsc:
		m.closeModelPicker()
		return m, nil
	case tea.KeyUp:
		if m.modelPickerCursor > 0 {
			m.modelPickerCursor--
		}
		return m, nil
	case tea.KeyDown:
		if m.modelPickerCursor < len(m.modelPickerItems)-1 {
			m.modelPickerCursor++
		}
		return m, nil
	case tea.KeyEnter:
		if len(m.modelPickerItems) == 0 {
			m.closeModelPicker()
			return m, nil
		}
		picked := m.modelPickerItems[m.modelPickerCursor]
		nextP, err := provider.NewFromSpec(m.cfg.rootCtx, picked.spec, m.cfg.envCfg)
		if err != nil {
			m.closeModelPicker()
			m.blocks = append(m.blocks, chatBlock{kind: blkAlert, title: "Switch Failed", text: err.Error(), isError: true})
			m.syncViewport(true)
			return m, nil
		}
		_ = m.cfg.sess.SwitchProvider(nextP)
		m.closeModelPicker()
		m.blocks = append(m.blocks, chatBlock{
			kind: blkInfo,
			text: fmt.Sprintf("✓ Switched to %s (%s) — canonical history (%d msgs) preserved.",
				nextP.Name(), nextP.Model(), len(m.cfg.sess.History())),
		})
		m.syncViewport(true)
		return m, nil
	case tea.KeyPgUp, tea.KeyCtrlU:
		m.viewport.HalfPageUp()
		return m, nil
	case tea.KeyPgDown, tea.KeyCtrlD:
		m.viewport.HalfPageDown()
		return m, nil
	}
	return m, nil
}

// renderModelPicker 渲染底部 provider+model 选择列表。
func (m tuiModel) renderModelPicker() string {
	cur := m.cfg.sess.Provider()
	var lines []string
	lines = append(lines, styleBrand.Render("Switch Provider & Model")+"  "+styleDim.Render(
		fmt.Sprintf("current: %s (%s)", cur.Name(), cur.Model())))
	for i, it := range m.modelPickerItems {
		marker := "  "
		style := lipgloss.NewStyle()
		if i == m.modelPickerCursor {
			marker = "▸ "
			style = styleInfo.Bold(true)
		}
		lines = append(lines, fmt.Sprintf("%s%s%-11s %s", marker, style.Render(""), it.proto, style.Render(it.model)))
	}
	lines = append(lines, styleDim.Render("↑/↓ select · Enter switch · Esc cancel"))
	return tuiApprovalBox.Width(max(20, m.width-2)).Render(strings.Join(lines, "\n"))
}

func (m tuiModel) renderBottomPanel() string {
	if m.pendingApproval != nil {
		return m.renderApprovalCard()
	}
	if m.pendingLearn != nil {
		return m.renderLearnCard()
	}
	if m.state == stateModelPicker {
		return m.renderModelPicker()
	}
	return m.renderInput()
}

func (m tuiModel) renderApprovalCard() string {
	req := m.pendingApproval.req
	box := tuiApprovalBox
	riskBadge := badgeBusy.Render("⚠ SIDE EFFECT")
	if req.Risk == tool.RiskDangerous {
		box = tuiDangerApprovalBox
		riskBadge = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#F87171")).Padding(0, 1).Render("🔥 DANGEROUS")
	}

	innerW := max(20, m.width-4)
	headerLine := fmt.Sprintf("%s  %s  %s",
		riskBadge,
		styleToolName.Render(req.ToolName),
		styleDim.Render(fmt.Sprintf("Approval %d/%d · Step %d", req.Index, req.Total, req.Step)),
	)

	var lines []string
	lines = append(lines, headerLine)
	lines = append(lines, styleKey.Render(truncateRunes(req.Summary, max(20, innerW-2))))
	if strings.TrimSpace(req.ReviewNote) != "" {
		lines = append(lines, styleWarn.Render("🤖 "+truncateRunes(req.ReviewNote, max(20, innerW-5))))
	}

	if strings.TrimSpace(req.Preview) != "" {
		previewLines := strings.Split(req.Preview, "\n")
		maxPreview := 6
		if len(previewLines) > maxPreview {
			previewLines = append(previewLines[:maxPreview], fmt.Sprintf("... (+%d more line(s))", len(previewLines)-maxPreview))
		}
		for _, pl := range previewLines {
			lines = append(lines, styleDim.Render(truncateRunes(pl, max(20, innerW-2))))
		}
	}

	if m.denyReasonMode {
		lines = append(lines, styleWarn.Render("Enter denial guidance for the model (Enter send · Esc back):"))
		lines = append(lines, m.reasonInput.View())
	} else {
		var actions []string
		actions = append(actions, styleOK.Render("[Y]")+" allow once")
		if req.CanAllowSession && req.ScopeKey != "" {
			actions = append(actions, styleInfo.Render("[A]")+" session ("+req.ScopeKey+")")
		}
		actions = append(actions, styleErr.Render("[N]")+" deny")
		actions = append(actions, styleWarn.Render("[R]")+" deny w/ reason")
		actions = append(actions, styleDim.Render("[Esc] cancel turn"))
		lines = append(lines, strings.Join(actions, "  ·  "))
	}

	return box.Width(max(20, m.width-2)).Render(strings.Join(lines, "\n"))
}

func (m tuiModel) renderInput() string {
	box := tuiInputBox
	if m.state != stateIdle {
		box = tuiInputBusyBox
	}
	return box.Width(max(20, m.width-2)).Render(m.input.View())
}

func (m tuiModel) renderStatusBar() string {
	total, steps := m.cfg.sess.UsageSnapshot()
	inner := max(0, m.width-2) // tuiStatusBar has one cell of padding on each side.
	budget := inner
	if m.state != stateIdle && inner >= 76 {
		budget -= 14 // leave space for an elapsed time or an approval hint
	}
	bar := formatUsageBar(budget, total, steps)
	free := inner - lipgloss.Width(bar)
	room := free - 2

	var left string
	switch {
	case m.pendingApproval != nil && m.denyReasonMode:
		left = firstFit(room, "Deny Reason: Enter submit to model · Esc back to choices · Ctrl+C cancel turn",
			"Enter submit · Esc back", "Esc back")
	case m.pendingApproval != nil:
		left = firstFit(room, "HITL Approval: [Y]/Enter once · [A] session · [N] deny · [R] reason · PgUp/Dn scroll · Esc cancel",
			"[Y] once · [A] session · [N] deny · [R] reason", "Y/A/N/R")
	case m.pendingLearn != nil && m.autoConfirm:
		left = firstFit(room, "RSI · Y apply · N/Esc later · PgUp/Dn scroll preview", "Y apply · N later", "Y/N")
	case m.pendingLearn != nil:
		left = firstFit(room, "/learn Confirm: [Y]/Enter confirm · [N]/Esc cancel · PgUp/Dn scroll preview",
			"Y save · N cancel", "Y/N")
	case m.state != stateIdle:
		elapsed := fmt.Sprintf("%s %.1fs", m.spinner.View(), time.Since(m.opStartedAt).Seconds())
		left = firstFit(room, elapsed+" · "+m.statusText+" · Esc cancel", elapsed+" · Esc cancel", elapsed, m.spinner.View())
	case m.cfg.learner != nil && m.cfg.learner.cancel == nil && m.cfg.learner.ready != nil && m.cfg.learner.ready.Blocked == "":
		left = firstFit(room, "Ctrl+L review Skill draft · Enter send · Ctrl+C quit", "Ctrl+L review draft", "Ctrl+L")
	default:
		thinkHint := "Ctrl+T hide thinking"
		if m.hideThinking {
			thinkHint = "Ctrl+T show thinking"
		}
		left = firstFit(room, "Enter send · Shift+Tab mode · "+thinkHint+" · Ctrl+C quit",
			"Enter send · Shift+Tab mode · /help", "Shift+Tab mode · /help", "/help")
	}
	return tuiStatusBar.Render(left + strings.Repeat(" ", free-lipgloss.Width(left)) + bar)
}

func (m tuiModel) renderBlock(b chatBlock, width int) string {
	wrap := lipgloss.NewStyle().Width(width)

	switch b.kind {
	case blkInfo:
		return lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(lipgloss.Color("#475569")).
			PaddingLeft(1).
			Foreground(lipgloss.Color("#CBD5E1")).
			Width(width).
			Render(b.text)

	case blkUser:
		head := styleOK.Render("❯ You")
		body := wrap.Foreground(lipgloss.Color("#F8FAFC")).Render(b.text)
		return head + "\n" + body

	case blkThinking:
		if m.hideThinking {
			return styleThinkRail.Render(fmt.Sprintf("▸ 💭 Thinking (%d chars — press Ctrl+T to expand)", len([]rune(b.text))))
		}
		body := lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(lipgloss.Color("#475569")).
			PaddingLeft(1).
			Foreground(lipgloss.Color("#94A3B8")).
			Italic(true).
			Width(max(16, width-2)).
			Render(strings.TrimSpace(b.text))
		return styleThinkRail.Render("╭─ 💭 Thinking") + "\n" + body + "\n" + styleThinkRail.Render("╰─")

	case blkTools:
		statusTag := "running..."
		if b.done {
			statusTag = fmtDuration(b.duration)
		}
		var rows []string
		rows = append(rows, styleInfo.Render(fmt.Sprintf("⚙ Tool Calls (step %d · %d parallel · %s)", b.step, len(b.tools), statusTag)))
		for i, item := range b.tools {
			branch := "├─"
			if i == len(b.tools)-1 {
				branch = "╰─"
			}
			args := compactArgs(item.Args, max(24, width-36))
			if !b.done {
				icon := styleToolName.Render("▶")
				switch {
				case item.Blocked:
					icon = styleWarn.Render("⊘")
				case item.Denied:
					icon = styleErr.Render("✕")
				}
				rows = append(rows, fmt.Sprintf("  %s %s %s %s", styleDim.Render(branch), icon, styleToolName.Render(item.Name), styleToolArgs.Render(args)))
				continue
			}
			switch {
			case item.Blocked:
				rows = append(rows, fmt.Sprintf("  %s %s %s %s", styleDim.Render(branch), styleWarn.Render("⊘"), styleToolName.Render(item.Name), styleWarn.Render("blocked (repeated call)")))
			case item.Denied:
				rows = append(rows, fmt.Sprintf("  %s %s %s %s", styleDim.Render(branch), styleErr.Render("✕"), styleToolName.Render(item.Name), styleErr.Render("denied by user")))
			case item.IsError:
				rows = append(rows, fmt.Sprintf("  %s %s %s %s", styleDim.Render(branch), styleErr.Render("✗"), styleToolName.Render(item.Name), styleErr.Render(compactArgs(item.Output, max(24, width-30)))))
			default:
				rows = append(rows, fmt.Sprintf("  %s %s %s %s %s",
					styleDim.Render(branch),
					styleOK.Render("✓"),
					styleToolName.Render(item.Name),
					styleToolArgs.Render(args),
					styleDim.Render("["+summarizeToolOutput(item.Output)+"]"),
				))
			}
		}
		return strings.Join(rows, "\n")

	case blkAssistant:
		head := styleAsstHead.Render("◆ Assistant")
		if b.glamoured {
			// glamour 已完成排版与换行，二次 wrap 会破坏 ANSI 富文本布局
			return head + "\n" + b.text
		}
		body := wrap.Render(b.text)
		return head + "\n" + body

	case blkFooter:
		return styleFoot.Width(width).Render(b.text)

	case blkAlert:
		titleStyle := styleWarn
		if b.isError {
			titleStyle = styleErr
		}
		return fmt.Sprintf("%s %s", titleStyle.Render(b.title+":"), wrap.Render(b.text))
	}
	return b.text
}

func renderModeBadge(mode agent.ApprovalMode) string {
	switch mode {
	case agent.ModeAuto:
		return badgeModeAuto.Render("⚙ AUTO")
	case agent.ModeYOLO:
		return badgeModeYOLO.Render("⚡ YOLO")
	case agent.ModeReadOnly:
		return badgeModeReadOnly.Render("👁 PLAN")
	default:
		return badgeModeAsk.Render("🛡 ASK")
	}
}

func formatModeSwitchMessage(mode agent.ApprovalMode) string {
	switch mode {
	case agent.ModeAuto:
		return "⚙ Approval mode -> AUTO (AI Reviewer auto-approves safe calls via structured JSON; uncertain or red-line actions escalate to human)."
	case agent.ModeYOLO:
		return "⚡ Approval mode -> YOLO (accepts ALL tools & shell commands without prompting)."
	case agent.ModeReadOnly:
		return "👁 Approval mode -> READONLY/PLAN (read-only tools only; write_file, exec, and MCP writes are blocked)."
	default:
		return "🛡 Approval mode -> ASK (prompts for write_file, exec, and MCP tools; read-only tools auto-pass)."
	}
}

func formatTurnFooterText(p provider.Provider, res agent.TurnResult) string {
	u := res.Usage
	parts := []string{
		fmt.Sprintf("%s · %s", p.Name(), p.Model()),
		fmt.Sprintf("%d step(s)", res.Steps),
		fmt.Sprintf("in %s (Turn cache %s)", fmtTokens(u.TotalInput()), cacheHit(u)),
		fmt.Sprintf("out %s (think %s)", fmtTokens(u.Output), fmtTokens(u.Reasoning)),
		formatBudget(res.Stats),
		fmtDuration(res.Duration),
	}
	if res.EvidenceReview != "" {
		parts = append(parts, "review "+res.EvidenceReview)
	}
	if res.StoppedByGuard {
		parts = append(parts, "guard_stop")
	}
	if res.Truncated {
		parts = append(parts, "truncated (max tokens; raise -max-tokens)")
	}
	return "─ " + strings.Join(parts, " │ ")
}

func tickElapsedCmd() tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(t time.Time) tea.Msg {
		return tuiTickElapsed(t)
	})
}

func (m tuiModel) harnessLine() string {
	src := m.cfg.harnessSource
	if src == "" {
		src = "embedded"
	}
	if m.cfg.harnessFP == "" {
		return src
	}
	return fmt.Sprintf("%s · fp %s", src, m.cfg.harnessFP)
}

func runBubbleTeaTUI(cfg tuiConfig, bridge *tuiBridge) error {
	model := newTUIModel(cfg)
	out := newIMETTYWriter(os.Stdout, model.imeCursor)
	prog := tea.NewProgram(
		model,
		tea.WithOutput(out),
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)
	bridge.attach(prog)
	_, err := prog.Run()
	return err
}

// webSearchBadge 在顶栏右侧提示原生联网搜索是否实际生效。
func webSearchBadge(sess *agent.Session) string {
	if sess.WebSearchEnabled() && provider.SupportsWebSearch(sess.Provider()) {
		return "🌐 web · "
	}
	return ""
}
