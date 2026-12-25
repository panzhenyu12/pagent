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
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/experience"
	iharness "github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/harness/substrate"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/mcp"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "skills" {
		if err := manageSkills(os.Args[2:], os.Stdout); err != nil && err != flag.ErrHelp {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	var (
		reviewMin    = flag.Int("evidence-review-min-tools", 0, "successful calls before a tool-free evidence review (interactive default from harness, 0 disables)")
		reviewDev    = flag.Bool("review-dev", false, "one development recheck for explicit Verify: commands, keeping the existing approval policy")
		verifyCSV    = flag.Bool("verify-outcomes", false, "check unordered CSV results locally and fill bounded page gaps (requires on-demand review)")
		journal      = flag.String("experience", "", "trusted local journal with a confirmed active conflict check")
		selfReview   = flag.Bool("self-review", false, "review the draft once with read-only tools before showing the answer (uses model)")
		onDemand     = flag.Bool("review-on-demand", false, "review once only when this turn lacks evidence (uses model if triggered)")
		reviewRule   = flag.String("review-rule", "", "optional check for fixed or on-demand review")
		providerSpec = flag.String("provider", "", "initial provider spec (default from harness): responses[:model] | chat[:model] | claude[:model] | gemini[:model]")
		rootDir      = flag.String("root", ".", "workspace root directory exposed to tools")
		skillsDirs   = flag.String("skills", "skills", "comma-separated directories to discover */SKILL.md (empty to disable)")
		learnMode    = flag.String("learn-mode", "", "learning mode: context | independent (default from harness)")
		trackSkills  = flag.Bool("skill-feedback", false, "contextual skill suggestions and local feedback (default from harness in interactive sessions)")
		autoLearn    = flag.Bool("auto-learn", false, "suggest learning after evidence in interactive sessions (default from harness)")
		learnScope   = flag.String("learn-scope", "workspace", "personal Skill library: workspace with shared Skills, or global (legacy only)")
		learnDir     = flag.String("learn-dir", "", "personal directory for /learn skills (default ~/.config/pagent/skills; outside git repos)")
		mcpConfig    = flag.String("mcp", "", "optional path to mcp.json for bridging external stdio/HTTP MCP servers")
		autoSession  = flag.Bool("auto-session", false, "save local plaintext session traces (default on for interactive terminals, off for -p and pipes)")
		sessionPath  = flag.String("session", "", "optional JSONL file path for append-only session persistence & resume")
		envPath      = flag.String("env", ".env", "path to .env file")
		harnessDir   = flag.String("harness", "", "explicit harness directory overriding embedded defaults (system_prompt.md + config.json)")
		maxSteps     = flag.Int("max-steps", 150, "max model steps per user turn")
		budget       = flag.Float64("budget", 5_000_000, "set weighted token budget per turn and enable its stop unless -budget-stop=false")
		budgetStop   = flag.Bool("budget-stop", false, "finish without tools at the weighted token threshold")
		maxRepeat    = flag.Int("max-repeat", 4, "max identical tool calls per turn before LoopGuard blocks")
		maxTokens    = flag.Int("max-tokens", 0, "max output tokens per model call (0 = provider default, e.g. 8192 for claude)")
		webSearch    = flag.Bool("web-search", true, "enable the provider's native server-side web search (OpenAI Responses / Anthropic only; toggle with /search)")
		thinking     = flag.String("thinking", "", "extended thinking level: off | auto | low | medium | high (default from harness)")
		maxContinue  = flag.Int("max-continue", agent.DefaultMaxContinuations, "auto-continue attempts when a reply is cut off by max tokens (0 = disable)")
		autoCompact  = flag.Int("auto-compact", 0, "auto-compact context threshold in tokens (0 = manual /compact only)")
		oneShot      = flag.String("p", "", "run a single prompt non-interactively and exit")
		enableTUI    = flag.Bool("tui", true, "use full-screen Bubble Tea TUI for interactive TTY sessions (false = plain line REPL)")
		approvalMode = flag.String("mode", "ask", "approval mode: ask | auto | yolo (accept all) | readonly (plan)")
		autoApprove  = flag.Bool("auto-approve", false, "shorthand for -mode yolo (accept all tools without prompting)")
	)
	flag.Parse()
	if *reviewMin < 0 {
		fmt.Fprintln(os.Stderr, "-evidence-review-min-tools must be non-negative")
		os.Exit(2)
	}
	var conflictGate string
	if *journal != "" {
		if *selfReview || *onDemand || *reviewRule != "" {
			fmt.Fprintln(os.Stderr, "-experience cannot override another review")
			os.Exit(2)
		}
		rule, err := experience.ActiveRule(*journal)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		*reviewRule = rule.Rule
		conflictGate = "rows"
		if rule.CheckContract {
			conflictGate = "contract"
		}
		if rule.CheckOutcomes {
			conflictGate = "outcomes"
		}
		if rule.CheckPages {
			conflictGate = "outcome-pages"
		}
		if rule.CheckFilters {
			conflictGate = "filtered"
		}
		*onDemand = true
	}
	if *reviewDev && (*selfReview || *onDemand) {
		fmt.Fprintln(os.Stderr, "-review-dev cannot be combined with another review")
		os.Exit(2)
	}
	if *verifyCSV {
		if !*onDemand || (*journal != "" && (conflictGate != "outcome-pages" || !strings.Contains(*reviewRule, review.OutcomeEvidence))) {
			fmt.Fprintln(os.Stderr, "-verify-outcomes requires -review-on-demand or an active located experience")
			os.Exit(2)
		}
		conflictGate = "outcome-pages"
		if !strings.Contains(*reviewRule, review.OutcomeEvidence) {
			*reviewRule = strings.TrimSpace(*reviewRule + " " + review.OutcomeEvidence)
		}
	}
	if *selfReview && *onDemand {
		fmt.Fprintln(os.Stderr, "choose either -self-review or -review-on-demand")
		os.Exit(2)
	}
	if !*selfReview && !*onDemand && *reviewRule != "" {
		fmt.Fprintln(os.Stderr, "-review-rule requires -self-review or -review-on-demand")
		os.Exit(2)
	}

	// 采集用户显式传入的 flag 名集合（用于区分「显式 CLI 值」与「未设置」，
	// 保证最终优先级严格为：显式 CLI flag > 外部 Harness 配置 > 内嵌默认）。
	explicitFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) { explicitFlags[f.Name] = true })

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

	// ── 加载 Harness（版本化 system prompt + policy config）────────────────────
	// 解析优先级：-harness flag > PAGENT_HARNESS_DIR 环境变量 > ~/.config/pagent/harness（若存在）> 内嵌默认。
	// 注意：不做 CWD 自动探测（防不可信仓库 Prompt 注入）。
	harnessPath := strings.TrimSpace(*harnessDir)
	if harnessPath == "" {
		harnessPath = strings.TrimSpace(os.Getenv("PAGENT_HARNESS_DIR"))
	}
	h, err := iharness.Resolve(harnessPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: load harness: %v\n", err)
		os.Exit(1)
	}

	// 把 harness config 中的策略字段应用为基线值；CLI 显式 flag 优先覆盖。
	hcfg := h.Config
	if !explicitFlags["provider"] {
		*providerSpec = hcfg.Provider
	}
	applyHarnessOverrides(hcfg, explicitFlags,
		maxSteps, budget, maxRepeat, maxTokens, webSearch, thinking, maxContinue, autoCompact)

	// MCP 配置解析优先级：-mcp 显式参数 > PAGENT_MCP_CONFIG（本地 .env / ~/.config/pagent/.env）。
	// 注意：不做工作目录自动探测 — CWD 下的 mcp.json 若非本人所有会引发任意命令执行风险。
	mcpPath := strings.TrimSpace(*mcpConfig)
	if mcpPath == "" {
		mcpPath = strings.TrimSpace(os.Getenv("PAGENT_MCP_CONFIG"))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := provider.NewFromSpec(ctx, *providerSpec, envCfg)
	if err != nil {
		ui.PrintError(fmt.Errorf("init provider %q failed: %w", *providerSpec, err))
		os.Exit(1)
	}

	if !explicitFlags["auto-session"] {
		*autoSession = isInteractiveTTY && strings.TrimSpace(*oneShot) == ""
	}
	store, sessionID, picker, err := openCLISession(*rootDir, *sessionPath, *autoSession)
	if err != nil {
		ui.PrintError(fmt.Errorf("open session: %w", err))
		os.Exit(1)
	}
	var artifacts *tool.ArtifactStore
	if store != nil {
		*sessionPath = store.Path()
		artDir := agent.ArtifactDir(*sessionPath)
		artifacts, err = tool.NewPersistentArtifactStore(artDir)
	} else {
		artifacts, err = tool.NewArtifactStore("")
	}
	if err != nil {
		ui.PrintError(fmt.Errorf("init artifact store failed: %w", err))
		os.Exit(1)
	}

	// 个人 /learn 技能存储目录（默认 ~/.config/pagent/skills，与任何 git 仓库物理隔离）
	learnDirOverride := strings.TrimSpace(*learnDir)
	if learnDirOverride == "" {
		learnDirOverride = strings.TrimSpace(os.Getenv("PAGENT_LEARN_DIR"))
	}
	learnRoot, learnedCasesDir, err := learn.DefaultDirs(learnDirOverride)
	if err != nil {
		ui.PrintError(err)
		os.Exit(1)
	}
	learnSkillsDir, learnedCasesDir, err := scopedLibrary(learnRoot, learnedCasesDir, *rootDir, *learnScope)
	if err != nil {
		ui.PrintError(err)
		os.Exit(1)
	}

	// 发现 Skills（工作区 -skills + 当前作用域的个人库；仅加载元数据拼入 SystemPrompt）
	discoveredSkills, err := discoverAllSkills(*rootDir, *skillsDirs, learnSkillsDir)
	if err != nil {
		ui.PrintError(fmt.Errorf("discover skills failed: %w", err))
		os.Exit(1)
	}
	discoveredSkills = skill.WithGuide(discoveredSkills)
	skillCatalog := skill.NewCatalog(discoveredSkills)
	if !explicitFlags["skill-feedback"] {
		*trackSkills = isInteractiveTTY && strings.TrimSpace(*oneShot) == "" && hcfg.Learning.Feedback != nil && *hcfg.Learning.Feedback
	}
	var feedback *learn.Feedback
	var recall agent.RecallSkills
	if *trackSkills && strings.TrimSpace(*oneShot) == "" {
		feedback, err = learn.NewFeedback(learnRoot, *rootDir, skillCatalog)
		if err != nil {
			ui.PrintError(err)
			os.Exit(1)
		}
		recall = feedback.Recall
	}

	// 1. 按固定顺序注册本地工具，保护 LLM Prefix Cache；OutputGuard 阈值支持 harness 覆盖
	reg := tool.NewRegistry()
	guardCfg := tool.DefaultOutputGuardConfig()
	if v := hcfg.OutputGuard.MaxLines; v != nil {
		guardCfg.MaxLines = *v
	}
	if v := hcfg.OutputGuard.MaxBytes; v != nil {
		guardCfg.MaxBytes = *v
	}
	if v := hcfg.OutputGuard.HeadLines; v != nil {
		guardCfg.HeadLines = *v
	}
	if v := hcfg.OutputGuard.TailLines; v != nil {
		guardCfg.TailLines = *v
	}
	if v := hcfg.OutputGuard.HeadBytes; v != nil {
		guardCfg.HeadBytes = *v
	}
	if v := hcfg.OutputGuard.TailBytes; v != nil {
		guardCfg.TailBytes = *v
	}
	roots := []string{learnSkillsDir}
	if shared := learn.SharedDir(learnSkillsDir); shared != "" {
		roots = append(roots, shared)
	}
	for _, d := range strings.Split(*skillsDirs, ",") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if !filepath.IsAbs(d) {
			d = filepath.Join(*rootDir, d)
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			ui.PrintError(err)
			os.Exit(1)
		}
		roots = append(roots, abs)
	}
	readSkillTool := substrate.ReadSkill(skillCatalog, roots)
	if feedback != nil {
		readSkillTool = versionedSkillTool(readSkillTool, feedback)
	}
	caseTool := readCaseTool(skillCatalog, learnSkillsDir)
	if hcfg.Learning.MaxCases != nil && *hcfg.Learning.MaxCases > 0 {
		readSkillTool = withCaseHints(readSkillTool, skillCatalog, learnSkillsDir)
		if err := reg.RegisterWithGuard(caseTool, artifacts, guardCfg); err != nil {
			ui.PrintError(err)
			os.Exit(1)
		}
	}
	for _, def := range []tool.ToolDef{
		tool.NewRGSearchToolWithGuard(*rootDir, guardCfg),
		tool.NewReadFileTool(*rootDir),
		searchSkillsTool(skillCatalog),
		readSkillTool,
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

	systemPrompt := h.SystemPrompt + skill.FormatPromptSection(discoveredSkills)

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

	if !explicitFlags["evidence-review-min-tools"] && isInteractiveTTY && strings.TrimSpace(*oneShot) == "" && hcfg.EvidenceReviewMinTools != nil {
		*reviewMin = *hcfg.EvidenceReviewMinTools
	}
	if *selfReview || *onDemand || *reviewDev {
		*reviewMin = 0
	}
	var reviewPrompt string
	if *selfReview || *onDemand {
		if *onDemand && strings.TrimSpace(*reviewRule) == "" {
			*reviewRule = review.EvidenceRule
		}
		reviewPrompt = agent.ReviewPrompt(*reviewRule)
		// Both frontends render the final TurnResult when there are no deltas.
		onDelta = nil
	}
	if *reviewDev {
		onDelta = nil
	}
	sess, err := (review.Options{ReviewDevelopment: *reviewDev, VerifyOutcomes: *verifyCSV, ReviewOnDemand: *onDemand, ConflictGate: conflictGate}).NewSession(agent.SessionConfig{
		EvidenceReviewMinTools: *reviewMin,

		RecallSkills: recall,
		SkillNames:   skillCatalog.Names,

		SelfReviewPrompt: reviewPrompt,

		ID:           sessionID,
		SystemPrompt: systemPrompt,
		Provider:     p,
		Registry:     reg,
		OutputGuard:  guardCfg,
		Artifacts:    artifacts,
		Store:        store,
		RootDir:      *rootDir,
		Approver:     approver,
		ApprovalMode: parsedMode,
		GuardConfig: agent.LoopGuardConfig{
			MaxSteps:          *maxSteps,
			MaxWeightedBudget: *budget,
			DisableBudgetStop: !budgetStopEnabled(hcfg.Guard, explicitFlags, *budgetStop),
			MaxRepeatCalls:    *maxRepeat,
		},
		ToolTimeout: func() time.Duration {
			if hcfg.ToolTimeoutSecs != nil {
				return time.Duration(*hcfg.ToolTimeoutSecs) * time.Second
			}
			return 30 * time.Second
		}(),
		Compaction: agent.CompactionConfig{
			MaxContextTokens: *autoCompact,
			KeepRecentMessages: func() int {
				if v := hcfg.Compaction.KeepRecentMessages; v != nil {
					return *v
				}
				return 0
			}(),
			TriggerRatio: func() float64 {
				if v := hcfg.Compaction.TriggerRatio; v != nil {
					return *v
				}
				return 0
			}(),
		},
		WebSearch:          *webSearch,
		ThinkingLevel:      parseThinkingLevel(*thinking),
		HarnessFingerprint: h.Fingerprint,
		OnEvent:            onEvent,
		MaxOutputTokens:    *maxTokens,
		MaxContinuations:   continuationsFlag(*maxContinue),
		OnDelta:            onDelta,
	})
	if err != nil {
		ui.PrintError(fmt.Errorf("init session failed: %w", err))
		os.Exit(1)
	}
	defer sess.Close()

	lc := hcfg.Learning
	if explicitFlags["learn-mode"] {
		if *learnMode != "context" && *learnMode != "independent" {
			ui.PrintError(fmt.Errorf("invalid -learn-mode"))
			os.Exit(2)
		}
		lc.Mode = *learnMode
	}
	if explicitFlags["auto-learn"] {
		lc.Auto = autoLearn
	}
	if !isInteractiveTTY {
		lc.Auto = nil
	}
	learner := &learningController{feedback: feedback, cfg: lc, sess: sess, catalog: skillCatalog}
	if store != nil {
		learner.reviewRoot, learner.workspace, learner.curationRoot = learnSkillsDir, *rootDir, learnRoot
		learner.restoreRecent()
		if picker != nil {
			learner.sessionsDir = picker.dir
		}
	}
	defer learner.clear()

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
			rootCtx:         ctx,
			sess:            sess,
			reg:             reg,
			skills:          discoveredSkills,
			learner:         learner,
			skillCatalog:    skillCatalog,
			basePrompt:      h.SystemPrompt,
			harnessSource:   h.Source,
			harnessFP:       h.Fingerprint,
			skillsFlag:      *skillsDirs,
			learnSkillsDir:  learnSkillsDir,
			learnedCasesDir: learnedCasesDir,
			mcpCount:        len(mcpToolNames),
			rootDir:         *rootDir,
			sessionPath:     *sessionPath,
			picker:          picker,
			envCfg:          envCfg,
		}, bridge); err != nil {
			ui.PrintError(fmt.Errorf("tui exited with error: %w", err))
			os.Exit(1)
		}
		return
	}

	// 3) 非 TTY 管道或显式 -tui=false 时回退到行式 Lipgloss REPL
	ui.PrintBanner(sess.ID(), sess.Provider(), *rootDir, len(discoveredSkills), len(mcpToolNames), len(sess.History()), h.Source, h.Fingerprint)

	if picker != nil {
		ui.PrintInfo(picker.notice())
	}
	if notice := learner.notice(); notice != "" {
		ui.PrintInfo(strings.TrimSpace(notice))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	for {
		for isInteractiveTTY && learner.offer && learner.ready != nil {
			learner.offer = false
			confirmLearning(scanner, learner, skillCatalog, h.SystemPrompt, *rootDir, *skillsDirs, learnSkillsDir, learnedCasesDir, learner.ready, ui)
		}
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
			if handleCommand(ctx, line, scanner, sess, picker, reg, learner, skillCatalog, h.SystemPrompt, *rootDir, *skillsDirs, learnSkillsDir, learnedCasesDir, envCfg, ui) {
				break
			}
			continue
		}

		ui.BeginTurn()
		res, err := sess.RunTurn(ctx, line)
		if err != nil {
			learner.observe(nil)
			ui.PrintError(err)
			continue
		}
		if !ui.StreamedText() {
			ui.PrintFallbackAnswer(res.Answer)
		}
		ui.PrintTurnFooter(sess.Provider(), res)
		if line := learner.observe(&res); line != "" {
			ui.PrintInfo(line)
		}
		if job := learner.automatic(ctx, &res); job != nil {
			ui.PrintInfo(learner.receive(job()))
		}
	}
}

// Keep usage and export sidecars at their established workspace keys. Each
// library owns its Skill revisions, examples and pending review checkpoints.
func scopedLibrary(root, cases, workspace, scope string) (string, string, error) {
	switch scope {
	case "global":
		return root, cases, nil
	case "workspace":
		hash, err := curation.WorkspaceHash(workspace)
		if err != nil {
			return "", "", err
		}
		for _, base := range []string{root, cases} {
			for _, sub := range []string{".workspaces", filepath.Join(".workspaces", hash[:32]), ".shared"} {
				info, err := os.Lstat(filepath.Join(base, sub))
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return "", "", err
				}
				if !info.IsDir() {
					return "", "", fmt.Errorf("expected a real directory for personal skill scope %q", sub)
				}
			}
		}
		return filepath.Join(root, ".workspaces", hash[:32]), filepath.Join(cases, ".workspaces", hash[:32]), nil
	default:
		return "", "", fmt.Errorf("invalid -learn-scope %q (workspace or global)", scope)
	}
}

func handleCommand(
	ctx context.Context,
	line string,
	scanner *bufio.Scanner,
	sess *agent.Session,
	picker *sessionPicker,
	reg *tool.Registry,
	learner *learningController,
	skillCatalog *skill.Catalog,
	basePrompt, rootDir, skillsFlag, learnSkillsDir, learnedCasesDir string,
	envCfg provider.EnvConfig,
	ui *TerminalUI,
) (shouldExit bool) {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])

	switch cmd {
	case "/exit", "/quit":
		ui.PrintInfo("bye!")
		return true
	case "/sessions":
		msg, switched, err := picker.command(sess, fields[1:])
		if switched {
			learner.clear()
			learner.restoreRecent()
			msg += learner.notice()
		}
		if err != nil {
			ui.PrintError(err)
		} else {
			ui.PrintInfo(msg)
		}
	case "/help":
		ui.PrintInfo("Commands: /model <spec> | /mode <ask|auto|yolo|readonly> | /search [on|off] | /thinking [level] | /skills | " + learnHelp + " | /tools | /approvals [clear] | /usage | /sessions [number|id] | /history | /compact | /reset | /exit")
	case "/thinking":
		if len(fields) > 1 {
			sess.SetThinkingLevel(parseThinkingLevel(fields[1]))
		}
		ui.PrintInfo(fmt.Sprintf("Current thinking level: %s", sess.ThinkingLevel()))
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
		ui.PrintSkills(skillCatalog.List())
	case "/learn":
		guidance := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
		job, info, err := learner.command(ctx, guidance, learnSkillsDir, learnedCasesDir)
		if err != nil {
			ui.PrintError(err)
			return false
		}
		if job == nil {
			ui.PrintInfo(info)
			return false
		}
		if info != "" {
			ui.PrintInfo(info)
		}
		r := job()
		if r.mode != "" {
			ui.PrintInfo(learnUsage(r))
		}
		prop, err := r.prop, r.err
		if err != nil {
			ui.PrintError(fmt.Errorf("learn failed: %w", err))
			return false
		}
		if prop.Action == "skip" {
			ui.PrintInfo("learn skipped: " + prop.SkipReason)
			return false
		}
		confirmLearning(scanner, learner, skillCatalog, basePrompt, rootDir, skillsFlag, learnSkillsDir, learnedCasesDir, prop, ui)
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
		ui.PrintUsage(sess.UsageSnapshot())
	case "/history":
		ui.PrintHistory(sess.History())
	case "/compact":
		if job := learner.automatic(ctx, nil); job != nil {
			ui.PrintInfo(learner.receive(job()))
		}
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
		if err := learner.forgetReview(); err != nil {
			ui.PrintError(err)
			return false
		}
		learner.clear()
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

// Automatic and manual reviews use the same explicit, local approval step.
func confirmLearning(scanner *bufio.Scanner, learner *learningController, skillCatalog *skill.Catalog, basePrompt, rootDir, skillsFlag, learnSkillsDir, learnedCasesDir string, prop *learn.Proposal, ui *TerminalUI) {
	targetPath := previewTarget(learnSkillsDir, prop)
	ui.PrintInfo(learn.FormatPreview(prop, targetPath))
	if prop.Blocked != "" {
		return
	}
	fmt.Printf("Confirm %s of %s? [y/N]: ", prop.Action, targetPath)
	if scanner == nil || !scanner.Scan() {
		ui.PrintInfo(learner.previewClosed(prop))
		return
	}
	ans := strings.ToLower(strings.TrimSpace(scanner.Text()))
	if ans != "y" && ans != "yes" {
		ui.PrintInfo(learner.previewClosed(prop))
		return
	}
	res, err := learn.Apply(learnSkillsDir, learnedCasesDir, prop)
	if err != nil {
		ui.PrintError(fmt.Errorf("save learned skill failed: %w", err))
		return
	}
	if err := learner.tagApplied(prop, res); err != nil {
		ui.PrintInfo("Skill saved · curation warning: " + err.Error())
	}
	if err := learner.afterApproval(prop); err != nil {
		ui.PrintError(err)
	}
	if refreshed, rerr := discoverAllSkills(rootDir, skillsFlag, learnSkillsDir); rerr == nil {
		refreshSkills(learner.sess, skillCatalog, basePrompt, refreshed, prop)
	} else {
		ui.PrintError(fmt.Errorf("skill saved but index refresh failed: %w", rerr))
	}
	msg := fmt.Sprintf("%s · %s v%d · %s", prop.Action, prop.SkillName, res.Version, res.SkillPath)
	if res.CasePath != "" {
		msg += fmt.Sprintf(" (abstract case -> %s)", res.CasePath)
	}
	ui.PrintSuccess(msg + learner.remainingIssue())
}
