package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/mcp"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

const defaultSystemPrompt = `You are pagent, a lightweight Go AI engineering agent built around Markdown + ripgrep.
Working principles:
1. Prefer checking INDEX.md or using rg_search first, then read exact line ranges with read_file instead of guessing.
2. If a tool output is truncated with an artifact_id, use read_artifact(artifact_id, start_line, end_line) to inspect only the lines you need.
3. Use write_file and exec carefully inside the workspace root when the task calls for creating/editing files or running commands.
4. Answer concisely and cite concrete file paths and line numbers when answering from documentation or code.
5. If a web search tool is available, use it for recent events, release versions, or external documentation, and cite the source URLs. If browser tools (mcp__chrome__*) are available, use them to open pages, inspect rendered content, or interact with web apps: call list_pages first to get a pageId, prefer take_snapshot over screenshots for reading page text, and use element uids from the latest snapshot for click/fill.`

func main() {
	var (
		providerSpec = flag.String("provider", "responses", "initial provider spec: responses[:model] | chat[:model] | claude[:model] | gemini[:model]")
		rootDir      = flag.String("root", ".", "workspace root directory exposed to tools")
		skillsDirs   = flag.String("skills", "skills", "comma-separated directories to discover */SKILL.md (empty to disable)")
		mcpConfig    = flag.String("mcp", "", "optional path to mcp.json for bridging external stdio/HTTP MCP servers")
		sessionPath  = flag.String("session", "", "optional JSONL file path for append-only session persistence & resume")
		envPath      = flag.String("env", ".env", "path to .env file")
		maxSteps     = flag.Int("max-steps", 50, "max model steps per user turn")
		budget       = flag.Float64("budget", 5_000_000, "max weighted token budget per turn")
		maxRepeat    = flag.Int("max-repeat", 4, "max identical tool calls per turn before LoopGuard blocks")
		maxTokens    = flag.Int("max-tokens", 0, "max output tokens per model call (0 = provider default, e.g. 8192 for claude)")
		webSearch    = flag.Bool("web-search", true, "enable the provider's native server-side web search (OpenAI Responses / Anthropic only; toggle with /search)")
		thinking     = flag.String("thinking", "", "extended thinking level: off | auto | low | medium | high (default auto — provider decides)")
		maxContinue  = flag.Int("max-continue", agent.DefaultMaxContinuations, "auto-continue attempts when a reply is cut off by max tokens (0 = disable)")
		autoCompact  = flag.Int("auto-compact", 0, "auto-compact context threshold in tokens (0 = manual /compact only)")
		oneShot      = flag.String("p", "", "run a single prompt non-interactively and exit")
		enableTUI    = flag.Bool("tui", true, "use full-screen Bubble Tea TUI for interactive TTY sessions (false = plain line REPL)")
		approvalMode = flag.String("mode", "ask", "approval mode: ask | auto | yolo (accept all) | readonly (plan)")
		autoApprove  = flag.Bool("auto-approve", false, "shorthand for -mode yolo (accept all tools without prompting)")
	)
	flag.Parse()

	ui := NewTerminalUI(os.Stdout)
	isInteractiveTTY := isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
	useBubbleTea := strings.TrimSpace(*oneShot) == "" && *enableTUI && isInteractiveTTY
	bridge := &tuiBridge{}

	if err := provider.LoadEnvFile(*envPath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: load env %s: %v\n", *envPath, err)
	}
	// 全局兜底配置：从任意工作目录直接运行 pagent 时自动读取 ~/.config/pagent/.env（不覆盖本地 .env）
	if home, err := os.UserHomeDir(); err == nil {
		_ = provider.LoadEnvFile(filepath.Join(home, ".config", "pagent", ".env"))
	}
	envCfg := provider.ReadEnvConfig()

	// MCP 配置解析优先级：-mcp 显式参数 > PAGENT_MCP_CONFIG（本地 .env / ~/.config/pagent/.env）。
	// 若均未提供且工作目录存在 ./mcp.json，则回退自动加载，免去每次都要传 -mcp 的负担。
	mcpPath := strings.TrimSpace(*mcpConfig)
	if mcpPath == "" {
		mcpPath = strings.TrimSpace(os.Getenv("PAGENT_MCP_CONFIG"))
	}
	if mcpPath == "" {
		if st, err := os.Stat(filepath.Join(".", "mcp.json")); err == nil && !st.IsDir() {
			mcpPath = filepath.Join(".", "mcp.json")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := provider.NewFromSpec(ctx, *providerSpec, envCfg)
	if err != nil {
		ui.PrintError(fmt.Errorf("init provider %q failed: %w", *providerSpec, err))
		os.Exit(1)
	}

	var artifacts *tool.ArtifactStore
	if strings.TrimSpace(*sessionPath) != "" {
		// 指定 -session 时将 Artifact 目录锚定在会话同级路径，确保断点续跑后历史 artifact_id 仍可读
		artDir := strings.TrimSuffix(*sessionPath, filepath.Ext(*sessionPath)) + ".artifacts"
		artifacts, err = tool.NewPersistentArtifactStore(artDir)
	} else {
		artifacts, err = tool.NewArtifactStore("")
	}
	if err != nil {
		ui.PrintError(fmt.Errorf("init artifact store failed: %w", err))
		os.Exit(1)
	}

	// 1. 按固定顺序注册本地工具，保护 LLM Prefix Cache
	reg := tool.NewRegistry()
	guardCfg := tool.DefaultOutputGuardConfig()
	for _, def := range []tool.ToolDef{
		tool.NewRGSearchTool(*rootDir),
		tool.NewReadFileTool(*rootDir),
		tool.NewReadAttachmentTool(*rootDir),
		tool.NewWriteFileTool(*rootDir),
		tool.NewExecTool(*rootDir),
	} {
		if err := reg.RegisterWithGuard(def, artifacts, guardCfg); err != nil {
			ui.PrintError(fmt.Errorf("register tool %q failed: %w", def.Name, err))
			os.Exit(1)
		}
	}
	if err := reg.Register(tool.NewReadArtifactTool(artifacts)); err != nil {
		ui.PrintError(fmt.Errorf("register read_artifact failed: %w", err))
		os.Exit(1)
	}

	// 2. 启动期桥接 MCP 工具（按 Server/Tool 稳定排序一次性注册，自动享有 OutputGuard/LoopGuard）
	var mcpMgr *mcp.Manager
	var mcpToolNames []string
	if mcpPath != "" {
		dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		mcpMgr, mcpToolNames, err = mcp.LoadAndBridge(dialCtx, mcpPath, reg, artifacts, guardCfg)
		cancel()
		if err != nil {
			ui.PrintError(fmt.Errorf("load mcp %q failed: %w", mcpPath, err))
			os.Exit(1)
		}
		defer mcpMgr.Close()
	}

	// 3. 发现 Skills（仅加载元数据拼入 SystemPrompt，按需由模型调用 read_file 披露全文）
	var discoveredSkills []skill.Skill
	if strings.TrimSpace(*skillsDirs) != "" {
		var dirs []string
		for _, d := range strings.Split(*skillsDirs, ",") {
			if s := strings.TrimSpace(d); s != "" {
				dirs = append(dirs, s)
			}
		}
		discoveredSkills, err = skill.Discover(*rootDir, dirs...)
		if err != nil {
			ui.PrintError(fmt.Errorf("discover skills failed: %w", err))
			os.Exit(1)
		}
	}
	systemPrompt := defaultSystemPrompt + skill.FormatPromptSection(discoveredSkills)

	var store *agent.SessionStore
	if strings.TrimSpace(*sessionPath) != "" {
		store, err = agent.OpenSessionStore(*sessionPath)
		if err != nil {
			ui.PrintError(fmt.Errorf("open session store %q failed: %w", *sessionPath, err))
			os.Exit(1)
		}
	}

	onEvent := ui.OnEvent
	onDelta := ui.OnDelta
	if useBubbleTea {
		onEvent = bridge.onEvent
		onDelta = bridge.onDelta
	}

	parsedMode, err := agent.ParseApprovalMode(*approvalMode)
	if err != nil {
		ui.PrintError(err)
		os.Exit(1)
	}
	if *autoApprove {
		parsedMode = agent.ModeYOLO
	}

	// 即使初始模式为 yolo，也挂载真实 Approver，方便会话中途用 /mode 或 Shift+Tab 热切回 ask/auto 时立即生效。
	var approver agent.Approver
	switch {
	case useBubbleTea:
		approver = agent.ApproverFunc(bridge.approve)
	case isInteractiveTTY:
		approver = agent.ApproverFunc(func(callCtx context.Context, req agent.ApprovalRequest) (agent.ApprovalResponse, error) {
			return ui.PromptApproval(callCtx, req, os.Stdin)
		})
	default:
		approver = agent.DenyAllApprover{}
	}

	sess, err := agent.NewSession(agent.SessionConfig{
		SystemPrompt: systemPrompt,
		Provider:     p,
		Registry:     reg,
		Artifacts:    artifacts,
		Store:        store,
		RootDir:      *rootDir,
		Approver:     approver,
		ApprovalMode: parsedMode,
		GuardConfig: agent.LoopGuardConfig{
			MaxSteps:          *maxSteps,
			MaxWeightedBudget: *budget,
			MaxRepeatCalls:    *maxRepeat,
		},
		ToolTimeout: 30 * time.Second,
		Compaction: agent.CompactionConfig{
			MaxContextTokens: *autoCompact,
		},
		WebSearch:        *webSearch,
		ThinkingLevel:    parseThinkingLevel(*thinking),
		OnEvent:          onEvent,
		MaxOutputTokens:  *maxTokens,
		MaxContinuations: continuationsFlag(*maxContinue),
		OnDelta:          onDelta,
	})
	if err != nil {
		ui.PrintError(fmt.Errorf("init session failed: %w", err))
		os.Exit(1)
	}
	defer sess.Close()

	// 1) 非交互单次模式（-p）：保留原一次性流式命令体验
	if strings.TrimSpace(*oneShot) != "" {
		ui.BeginTurn()
		res, err := sess.RunTurn(ctx, *oneShot)
		if err != nil {
			ui.PrintError(err)
			os.Exit(1)
		}
		if !ui.StreamedText() {
			ui.PrintFallbackAnswer(res.Answer)
		}
		ui.PrintTurnFooter(sess.Provider(), res)
		return
	}

	// 2) 交互式终端默认启动全屏 Bubble Tea TUI
	if useBubbleTea {
		if err := runBubbleTeaTUI(tuiConfig{
			rootCtx:     ctx,
			sess:        sess,
			reg:         reg,
			skills:      discoveredSkills,
			mcpCount:    len(mcpToolNames),
			rootDir:     *rootDir,
			sessionPath: *sessionPath,
			envCfg:      envCfg,
		}, bridge); err != nil {
			ui.PrintError(fmt.Errorf("tui exited with error: %w", err))
			os.Exit(1)
		}
		return
	}

	// 3) 非 TTY 管道或显式 -tui=false 时回退到行式 Lipgloss REPL
	ui.PrintBanner(sess.ID(), sess.Provider(), *rootDir, len(discoveredSkills), len(mcpToolNames), len(sess.History()))

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	for {
		ui.PrintPrompt(sess.Provider())
		if !scanner.Scan() {
			fmt.Println()
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "/") {
			if handleCommand(ctx, line, sess, reg, discoveredSkills, envCfg, ui) {
				break
			}
			continue
		}

		ui.BeginTurn()
		res, err := sess.RunTurn(ctx, line)
		if err != nil {
			ui.PrintError(err)
			continue
		}
		if !ui.StreamedText() {
			ui.PrintFallbackAnswer(res.Answer)
		}
		ui.PrintTurnFooter(sess.Provider(), res)
	}
}

func handleCommand(
	ctx context.Context,
	line string,
	sess *agent.Session,
	reg *tool.Registry,
	skills []skill.Skill,
	envCfg provider.EnvConfig,
	ui *TerminalUI,
) (shouldExit bool) {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])

	switch cmd {
	case "/exit", "/quit":
		ui.PrintInfo("bye!")
		return true
	case "/help":
		ui.PrintInfo("Commands: /model <spec> | /mode <ask|auto|yolo|readonly> | /search [on|off] | /skills | /tools | /approvals [clear] | /usage | /history | /compact | /reset | /exit")
	case "/search":
		if len(fields) >= 2 {
			on, err := parseOnOff(fields[1])
			if err != nil {
				ui.PrintError(err)
				return false
			}
			sess.SetWebSearch(on)
		}
		ui.PrintInfo(webSearchStatus(sess))
	case "/mode":
		if len(fields) < 2 {
			ui.PrintInfo(fmt.Sprintf("current approval mode: %s (options: ask | auto | yolo | readonly)", sess.ApprovalMode()))
			return false
		}
		m, err := agent.ParseApprovalMode(fields[1])
		if err != nil {
			ui.PrintError(err)
			return false
		}
		sess.SetApprovalMode(m)
		ui.PrintSuccess(fmt.Sprintf("approval mode switched to %s", m))
	case "/approvals":
		if len(fields) >= 2 && strings.ToLower(fields[1]) == "clear" {
			sess.ResetApprovals()
			ui.PrintSuccess("cleared session approval allowlist")
		} else if allows := sess.SessionApprovals(); len(allows) == 0 {
			ui.PrintInfo("session approval allowlist is empty")
		} else {
			ui.PrintInfo("session approvals: " + strings.Join(allows, ", "))
		}
	case "/skills":
		ui.PrintSkills(skills)
	case "/tools":
		ui.PrintTools(reg)
	case "/model":
		if len(fields) < 2 {
			ui.PrintInfo(fmt.Sprintf("current: %s (%s) — usage: /model <responses|chat|claude|gemini>[:model]",
				sess.Provider().Name(), sess.Provider().Model()))
			return false
		}
		nextP, err := provider.NewFromSpec(ctx, fields[1], envCfg)
		if err != nil {
			ui.PrintError(fmt.Errorf("switch failed: %w", err))
			return false
		}
		_ = sess.SwitchProvider(nextP)
		ui.PrintSuccess(fmt.Sprintf("switched to %s (%s) — canonical history (%d msgs) preserved",
			nextP.Name(), nextP.Model(), len(sess.History())))
	case "/usage":
		ui.PrintUsage(sess.TotalUsage())
	case "/history":
		ui.PrintHistory(sess.History())
	case "/compact":
		res, err := sess.Compact(ctx)
		if err != nil {
			ui.PrintError(fmt.Errorf("compact failed: %w", err))
			return false
		}
		if !res.Compacted {
			ui.PrintInfo("nothing to compact yet (need at least 2 user turns)")
			return false
		}
		ui.PrintSuccess(fmt.Sprintf("compacted %d message(s) -> active history now %d message(s)",
			res.DroppedCount, len(sess.History())))
	case "/reset":
		sess.Reset()
		ui.PrintSuccess("in-memory history cleared")
	default:
		ui.PrintError(fmt.Errorf("unknown command %q (type /help)", cmd))
	}
	return false
}

// continuationsFlag 将 CLI 语义（0 = 关闭）映射为 SessionConfig 语义（0 = 默认值，<0 = 关闭）。
func continuationsFlag(n int) int {
	if n <= 0 {
		return -1
	}
	return n
}

// parseOnOff 解析 /search 等开关命令参数。
func parseOnOff(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "1", "yes":
		return true, nil
	case "off", "false", "0", "no":
		return false, nil
	}
	return false, fmt.Errorf("expected on|off, got %q", v)
}

// webSearchStatus 描述原生联网搜索开关及当前 Provider 是否支持。
// firstNonEmptyStr 返回第一个非空字符串，供 tui.go 中构建 model picker 预设列表使用。
// parseThinkingLevel 把 CLI 字符串映射为 provider.ThinkingLevel（非法值静默降级为 auto）。
func parseThinkingLevel(s string) provider.ThinkingLevel {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off":
		return provider.ThinkingOff
	case "low":
		return provider.ThinkingLow
	case "medium":
		return provider.ThinkingMedium
	case "high":
		return provider.ThinkingHigh
	default:
		return provider.ThinkingAuto
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func webSearchStatus(sess *agent.Session) string {
	p := sess.Provider()
	switch {
	case !sess.WebSearchEnabled():
		return "web search: off (use /search on)"
	case provider.SupportsWebSearch(p):
		return fmt.Sprintf("web search: on — native server-side search via %s (%s)", p.Name(), p.Model())
	default:
		return fmt.Sprintf("web search: on, but %s has no native search — switch with /model responses or /model claude", p.Name())
	}
}
