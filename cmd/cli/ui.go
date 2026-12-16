package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-isatty"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

var (
	styleBrand = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8"))
	stylePill  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#38BDF8")).Padding(0, 1)
	styleBox   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("#475569")).Padding(0, 1)

	styleDim       = lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	styleThinkRail = lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	styleThinkText = lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Italic(true)

	styleAsstHead = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#A78BFA"))
	styleToolName = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8"))
	styleToolArgs = lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))

	styleOK    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399"))
	styleWarn  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FBBF24"))
	styleErr   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F87171"))
	styleInfo  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#C084FC"))
	styleSpin  = lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8"))
	styleFoot  = lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	styleKey   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#E2E8F0"))
	styleCaret = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399"))
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// TerminalUI 负责美观终端渲染：动态 Spinner、思考过程流式折叠栏、正文流式输出、工具状态卡片与底部账单栏。
type TerminalUI struct {
	out   io.Writer
	isTTY bool

	mu               sync.Mutex
	spinStop         chan struct{}
	spinDone         chan struct{}
	inThinking       bool
	inText           bool
	thinkAtLineStart bool
	streamedText     bool
	stepHadOutput    bool
}

// NewTerminalUI 创建终端渲染器；自动检测 TTY 以兼容交互终端与非交互管道重定向。
func NewTerminalUI(out *os.File) *TerminalUI {
	tty := out != nil && (isatty.IsTerminal(out.Fd()) || isatty.IsCygwinTerminal(out.Fd()))
	return &TerminalUI{
		out:   out,
		isTTY: tty,
	}
}

// BeginTurn 重置单轮渲染状态。
func (u *TerminalUI) BeginTurn() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopSpinnerLocked()
	u.inThinking = false
	u.inText = false
	u.thinkAtLineStart = false
	u.streamedText = false
	u.stepHadOutput = false
}

// StreamedText 返回本轮是否已通过 OnDelta 实时输出了正文。
func (u *TerminalUI) StreamedText() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.streamedText
}

// OnDelta 处理模型实时推送的思考（DeltaThinking）与正文（DeltaText）增量。
func (u *TerminalUI) OnDelta(d provider.StreamDelta) {
	if d.Text == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()

	u.stopSpinnerLocked()

	switch d.Kind {
	case provider.DeltaThinking:
		if u.inText {
			u.closeTextLocked()
		}
		if !u.inThinking {
			fmt.Fprintf(u.out, "\n%s\n", styleThinkRail.Render("╭─ 💭 Thinking"))
			u.inThinking = true
			u.thinkAtLineStart = true
		}
		u.writeThinkingLocked(d.Text)
		u.stepHadOutput = true

	case provider.DeltaText:
		if u.inThinking {
			u.closeThinkingLocked()
		}
		if !u.inText {
			fmt.Fprintf(u.out, "\n%s\n", styleAsstHead.Render("◆ Assistant"))
			u.inText = true
		}
		fmt.Fprint(u.out, d.Text)
		u.streamedText = true
		u.stepHadOutput = true
	}
}

// OnEvent 处理 Agent 内层循环的各类确定性状态事件。
func (u *TerminalUI) OnEvent(ev agent.TurnEvent) {
	u.mu.Lock()
	defer u.mu.Unlock()

	switch ev.Kind {
	case "step_start":
		u.closeStreamsLocked()
		u.stepHadOutput = false
		u.streamedText = false
		label := fmt.Sprintf("Step %d · %s (%s)", ev.Step, ev.Provider, ev.Model)
		if strings.Contains(ev.Message, "without tools") {
			label = fmt.Sprintf("Step %d · Synthesizing final answer (%s)", ev.Step, ev.Model)
		}
		u.startSpinnerLocked(label)

	case "step_done":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
		// 若本步既无思考也无正文（例如纯静默调工具），用一行精简状态体现耗时与 Token
		if !u.stepHadOutput && ev.Usage != nil {
			fmt.Fprintf(u.out, "%s\n",
				styleDim.Render(fmt.Sprintf("  · Step %d planned (%s · in=%d out=%d think=%d)",
					ev.Step, fmtDuration(ev.Duration), ev.Usage.TotalInput(), ev.Usage.Output, ev.Usage.Reasoning)))
		}

	case "tool_calls":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
		fmt.Fprintf(u.out, "\n%s\n", styleInfo.Render(fmt.Sprintf("⚙ Tool Calls (step %d · %d parallel)", ev.Step, len(ev.Tools))))
		for _, tc := range ev.Tools {
			icon := styleToolName.Render("  ├─ ▶")
			switch {
			case tc.Blocked:
				icon = styleWarn.Render("  ├─ ⊘")
			case tc.Denied:
				icon = styleErr.Render("  ├─ ✕")
			}
			fmt.Fprintf(u.out, "%s %s %s\n", icon, styleToolName.Render(tc.Name), styleToolArgs.Render(compactArgs(tc.Args, 76)))
		}
		u.startSpinnerLocked(fmt.Sprintf("Running %d tool(s)...", len(ev.Tools)))

	case "tool_done":
		u.stopSpinnerLocked()
		for i, item := range ev.Tools {
			branch := "├─"
			if i == len(ev.Tools)-1 {
				branch = "╰─"
			}
			switch {
			case item.Blocked:
				fmt.Fprintf(u.out, "  %s %s %s %s\n",
					styleDim.Render(branch),
					styleWarn.Render("⊘"),
					styleToolName.Render(item.Name),
					styleWarn.Render("blocked (repeated call guard)"))
			case item.Denied:
				fmt.Fprintf(u.out, "  %s %s %s %s\n",
					styleDim.Render(branch),
					styleErr.Render("✕"),
					styleToolName.Render(item.Name),
					styleErr.Render("denied by user"))
			case item.IsError:
				fmt.Fprintf(u.out, "  %s %s %s %s\n",
					styleDim.Render(branch),
					styleErr.Render("✗"),
					styleToolName.Render(item.Name),
					styleErr.Render(compactArgs(item.Output, 90)))
			default:
				summary := summarizeToolOutput(item.Output)
				fmt.Fprintf(u.out, "  %s %s %s %s\n",
					styleDim.Render(branch),
					styleOK.Render("✓"),
					styleToolName.Render(item.Name),
					styleDim.Render(fmt.Sprintf("%s · %s", summary, fmtDuration(ev.Duration))))
			}
		}

	case "tool_approved":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
		fmt.Fprintf(u.out, "  %s\n", styleDim.Render(ev.Message))

	case "guard_stop":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
		fmt.Fprintf(u.out, "\n%s %s\n", styleWarn.Render("⚡ Guard Stop:"), styleDim.Render(ev.Message))

	case "compacted":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
		fmt.Fprintf(u.out, "\n%s %s\n", styleInfo.Render("🗜 Compacted:"), styleDim.Render(ev.Message))

	case "continue":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
		fmt.Fprintf(u.out, "\n%s %s\n", styleInfo.Render("↪"), styleDim.Render(ev.Message))

	case "final":
		u.stopSpinnerLocked()
		u.closeStreamsLocked()
	}
}

// PrintBanner 渲染启动欢迎卡片。
func (u *TerminalUI) PrintBanner(sessionID string, p provider.Provider, rootDir string, skillsCount, mcpCount, resumedCount int, harnessSource, harnessFP string) {
	u.mu.Lock()
	defer u.mu.Unlock()

	header := fmt.Sprintf("%s  %s",
		styleBrand.Render("pagent"),
		stylePill.Render(fmt.Sprintf("%s · %s", p.Name(), p.Model())),
	)
	meta := styleDim.Render(fmt.Sprintf(
		"session: %s  │  root: %s  │  skills: %d  │  mcp tools: %d",
		sessionID, rootDir, skillsCount, mcpCount,
	))
	harnessLine := styleDim.Render(fmt.Sprintf("harness: %s · fp %s", harnessSource, harnessFP))
	cmds := styleDim.Render("commands: /model <spec> · /skills · /tools · /usage · /history · /compact · /reset · /help · /exit")
	lines := []string{header, meta, harnessLine, cmds}
	if resumedCount > 0 {
		lines = append(lines, styleOK.Render(fmt.Sprintf("↺ resumed %d message(s) from JSONL session log", resumedCount)))
	}
	fmt.Fprintln(u.out, styleBox.Render(strings.Join(lines, "\n")))
}

// PrintFallbackAnswer 当 Provider 未走流式（例如离线 Mock）时打印正文。
func (u *TerminalUI) PrintFallbackAnswer(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.out, "\n%s\n%s\n", styleAsstHead.Render("◆ Assistant"), text)
}

// PrintTurnFooter 渲染单轮结束后的统计底栏。
func (u *TerminalUI) PrintTurnFooter(p provider.Provider, res agent.TurnResult) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopSpinnerLocked()
	u.closeStreamsLocked()

	usage := res.Usage
	parts := []string{
		fmt.Sprintf("%s · %s", p.Name(), p.Model()),
		fmt.Sprintf("%d step(s)", res.Steps),
		fmt.Sprintf("in %s (cache %.0f%%)", fmtTokens(usage.TotalInput()), usage.CacheHitRatio()*100),
		fmt.Sprintf("out %s (think %s)", fmtTokens(usage.Output), fmtTokens(usage.Reasoning)),
		fmt.Sprintf("budget %s/%s", fmtTokens(int(res.Stats.WeightedUsed)), fmtTokens(int(res.Stats.BudgetLimit))),
		fmtDuration(res.Duration),
	}
	if res.StoppedByGuard {
		parts = append(parts, styleWarn.Render("guard_stop"))
	}
	if res.Truncated {
		parts = append(parts, styleWarn.Render("truncated (max tokens; raise -max-tokens)"))
	}
	line := "─ " + strings.Join(parts, " │ ")
	fmt.Fprintf(u.out, "\n%s\n", styleFoot.Render(line))
}

// PrintPrompt 打印交互提示符。
func (u *TerminalUI) PrintPrompt(p provider.Provider) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.out, "\n%s %s ",
		styleCaret.Render("❯"),
		styleDim.Render(fmt.Sprintf("[%s:%s]", p.Name(), p.Model())),
	)
}

// PrintInfo / PrintSuccess / PrintError 打印格式化状态消息。
func (u *TerminalUI) PrintInfo(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.out, "%s %s\n", styleInfo.Render("ℹ"), msg)
}

func (u *TerminalUI) PrintSuccess(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.out, "%s %s\n", styleOK.Render("✓"), msg)
}

func (u *TerminalUI) PrintError(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopSpinnerLocked()
	u.closeStreamsLocked()
	fmt.Fprintf(u.out, "\n%s %s\n", styleErr.Render("✗ Error:"), err.Error())
}

// PrintSkills 渲染已加载的技能列表。
func (u *TerminalUI) PrintSkills(skills []skill.Skill) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(skills) == 0 {
		fmt.Fprintln(u.out, styleDim.Render("  (no skills discovered)"))
		return
	}
	var rows []string
	rows = append(rows, styleKey.Render("Discovered Skills (Progressive Disclosure)"))
	for _, s := range skills {
		rows = append(rows, fmt.Sprintf("  %s %s %s",
			styleToolName.Render(fmt.Sprintf("%-14s", s.Name)),
			styleDim.Render("("+s.RelPath+")"),
			s.Description,
		))
	}
	fmt.Fprintln(u.out, styleBox.Render(strings.Join(rows, "\n")))
}

// PrintTools 渲染工具注册表（保持 Prefix Cache 顺序，并展示风险级别）。
func (u *TerminalUI) PrintTools(reg *tool.Registry) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var rows []string
	rows = append(rows, styleKey.Render("Registered Tools (Prefix-Cache Stable Order)"))
	for i, name := range reg.Names() {
		def, _ := reg.Get(name)
		rows = append(rows, fmt.Sprintf("  %s %s %s %s",
			styleDim.Render(fmt.Sprintf("[%d]", i)),
			styleToolName.Render(fmt.Sprintf("%-26s", def.Name)),
			styleDim.Render(fmt.Sprintf("[%-11s]", def.EffectiveRisk())),
			styleDim.Render(def.Description),
		))
	}
	fmt.Fprintln(u.out, styleBox.Render(strings.Join(rows, "\n")))
}

// PromptApproval 在非 Bubble Tea 的交互式 TTY 终端（如 -p 或 -tui=false）下执行同步人工审批。
func (u *TerminalUI) PromptApproval(ctx context.Context, req agent.ApprovalRequest, in io.Reader) (agent.ApprovalResponse, error) {
	if err := ctx.Err(); err != nil {
		return agent.ApprovalResponse{Decision: agent.ApprovalDeny}, err
	}

	u.mu.Lock()
	u.stopSpinnerLocked()
	u.closeStreamsLocked()

	riskLabel := styleWarn.Render("⚠ SIDE EFFECT")
	if req.Risk == tool.RiskDangerous {
		riskLabel = styleErr.Render("🔥 DANGEROUS")
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("%s  Approval %d/%d  ·  %s", riskLabel, req.Index, req.Total, styleToolName.Render(req.ToolName)))
	lines = append(lines, styleKey.Render(req.Summary))
	if strings.TrimSpace(req.ReviewNote) != "" {
		lines = append(lines, styleWarn.Render("🤖 "+req.ReviewNote))
	}
	if strings.TrimSpace(req.Preview) != "" {
		lines = append(lines, styleDim.Render(req.Preview))
	}
	fmt.Fprintln(u.out, "\n"+styleBox.Render(strings.Join(lines, "\n")))
	if req.CanAllowSession && req.ScopeKey != "" {
		fmt.Fprintf(u.out, "%s ", styleKey.Render(fmt.Sprintf("Approve? [y] allow once / [a] allow session (%s) / [n] deny / [r] deny with reason: ", req.ScopeKey)))
	} else {
		fmt.Fprintf(u.out, "%s ", styleKey.Render("Approve? [y] allow once / [n] deny / [r] deny with reason: "))
	}
	u.mu.Unlock()

	reader := bufio.NewReader(in)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		if ctx.Err() != nil {
			return agent.ApprovalResponse{Decision: agent.ApprovalDeny}, ctx.Err()
		}
		return agent.ApprovalResponse{Decision: agent.ApprovalDeny, Reason: "approval input closed"}, nil
	}
	choice := strings.ToLower(strings.TrimSpace(line))
	switch choice {
	case "y", "yes":
		return agent.ApprovalResponse{Decision: agent.ApprovalAllowOnce}, nil
	case "a", "always":
		if req.CanAllowSession && req.ScopeKey != "" {
			return agent.ApprovalResponse{Decision: agent.ApprovalAllowSession}, nil
		}
		return agent.ApprovalResponse{Decision: agent.ApprovalAllowOnce}, nil
	case "r", "reason":
		u.mu.Lock()
		fmt.Fprintf(u.out, "%s ", styleKey.Render("Deny reason (sent to model): "))
		u.mu.Unlock()
		reasonLine, _ := reader.ReadString('\n')
		return agent.ApprovalResponse{
			Decision: agent.ApprovalDeny,
			Reason:   strings.TrimSpace(reasonLine),
		}, nil
	default:
		return agent.ApprovalResponse{Decision: agent.ApprovalDeny}, nil
	}
}

// PrintUsage 渲染会话累计账单。
func (u *TerminalUI) PrintUsage(usage provider.NormalizedUsage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	w := provider.DefaultUsageWeights()
	content := strings.Join([]string{
		styleKey.Render("Session Token Ledger"),
		fmt.Sprintf("  Input      : %s  (uncached %s · cache_read %s · cache_write %s · hit %.1f%%)",
			styleKey.Render(fmtTokens(usage.TotalInput())),
			fmtTokens(usage.UncachedInput),
			styleOK.Render(fmtTokens(usage.CacheRead)),
			fmtTokens(usage.CacheWrite),
			usage.CacheHitRatio()*100,
		),
		fmt.Sprintf("  Output     : %s  (reasoning %s)",
			styleKey.Render(fmtTokens(usage.Output)),
			styleInfo.Render(fmtTokens(usage.Reasoning)),
		),
		fmt.Sprintf("  Weighted   : %s units", styleBrand.Render(fmt.Sprintf("%.0f", usage.WeightedUnits(w)))),
	}, "\n")
	fmt.Fprintln(u.out, styleBox.Render(content))
}

// PrintHistory 渲染规范历史与 ProviderMeta。
func (u *TerminalUI) PrintHistory(h []provider.Message) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(h) == 0 {
		fmt.Fprintln(u.out, styleDim.Render("  (empty history)"))
		return
	}
	var rows []string
	rows = append(rows, styleKey.Render(fmt.Sprintf("Canonical History (%d messages)", len(h))))
	for i, m := range h {
		roleLabel := styleKey.Render(fmt.Sprintf("%-9s", m.Role))
		switch m.Role {
		case provider.RoleUser:
			roleLabel = styleOK.Render(fmt.Sprintf("%-9s", m.Role))
		case provider.RoleAssistant:
			roleLabel = styleAsstHead.Render(fmt.Sprintf("%-9s", m.Role))
		case provider.RoleTool:
			roleLabel = styleToolName.Render(fmt.Sprintf("%-9s", m.Role))
		}
		meta := ""
		if m.ProviderMeta != nil {
			metaStr := m.ProviderMeta.Provider + "/" + m.ProviderMeta.Model
			if m.ProviderMeta.ResponseID != "" {
				metaStr += " resp=" + truncateRunes(m.ProviderMeta.ResponseID, 16)
			}
			meta = " " + styleDim.Render("["+metaStr+"]")
		}
		preview := truncateRunes(strings.ReplaceAll(m.Content, "\n", " "), 46)
		rows = append(rows, fmt.Sprintf("  %s %s%s %s %s",
			styleDim.Render(fmt.Sprintf("[%d]", i)),
			roleLabel,
			meta,
			styleDim.Render(fmt.Sprintf("calls=%d res=%d", len(m.ToolCalls), len(m.ToolResults))),
			styleDim.Render(fmt.Sprintf("%q", preview)),
		))
	}
	fmt.Fprintln(u.out, styleBox.Render(strings.Join(rows, "\n")))
}

func (u *TerminalUI) writeThinkingLocked(chunk string) {
	rail := styleThinkRail.Render("│ ")
	for _, ch := range chunk {
		if u.thinkAtLineStart {
			fmt.Fprint(u.out, rail)
			u.thinkAtLineStart = false
		}
		if ch == '\n' {
			fmt.Fprint(u.out, "\n")
			u.thinkAtLineStart = true
		} else {
			fmt.Fprint(u.out, styleThinkText.Render(string(ch)))
		}
	}
}

func (u *TerminalUI) closeThinkingLocked() {
	if !u.inThinking {
		return
	}
	if !u.thinkAtLineStart {
		fmt.Fprint(u.out, "\n")
	}
	fmt.Fprintf(u.out, "%s\n", styleThinkRail.Render("╰─"))
	u.inThinking = false
	u.thinkAtLineStart = false
}

func (u *TerminalUI) closeTextLocked() {
	if !u.inText {
		return
	}
	fmt.Fprint(u.out, "\n")
	u.inText = false
}

func (u *TerminalUI) closeStreamsLocked() {
	u.closeThinkingLocked()
	u.closeTextLocked()
}

func (u *TerminalUI) startSpinnerLocked(label string) {
	u.stopSpinnerLocked()
	if !u.isTTY {
		fmt.Fprintf(u.out, "%s %s\n", styleSpin.Render("⋯"), styleDim.Render(label))
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	u.spinStop = stop
	u.spinDone = done
	start := time.Now()

	go func() {
		defer close(done)
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		idx := 0
		render := func() {
			frame := styleSpin.Render(spinnerFrames[idx%len(spinnerFrames)])
			elapsed := styleDim.Render(fmt.Sprintf("(%.1fs)", time.Since(start).Seconds()))
			fmt.Fprintf(u.out, "\r\033[K%s %s %s", frame, styleDim.Render(label), elapsed)
			idx++
		}
		render()
		for {
			select {
			case <-stop:
				fmt.Fprint(u.out, "\r\033[K")
				return
			case <-ticker.C:
				render()
			}
		}
	}()
}

func (u *TerminalUI) stopSpinnerLocked() {
	if u.spinStop == nil {
		return
	}
	close(u.spinStop)
	<-u.spinDone
	u.spinStop = nil
	u.spinDone = nil
}

func compactArgs(raw string, maxRunes int) string {
	s := strings.Join(strings.Fields(raw), " ")
	return truncateRunes(s, maxRunes)
}

func summarizeToolOutput(out string) string {
	if strings.Contains(out, "saved as artifact_id=") {
		return "truncated -> artifact saved"
	}
	lines := strings.Count(out, "\n") + 1
	if out == "" {
		lines = 0
	}
	return fmt.Sprintf("%d lines, %dB", lines, len(out))
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

func fmtTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}

func fmtDuration(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}
