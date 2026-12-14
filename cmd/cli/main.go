package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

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
4. Answer concisely and cite concrete file paths and line numbers when answering from documentation or code.`

func main() {
	var (
		providerSpec = flag.String("provider", "responses", "initial provider spec: responses[:model] | chat[:model] | claude[:model] | gemini[:model]")
		rootDir      = flag.String("root", ".", "workspace root directory exposed to tools")
		skillsDirs   = flag.String("skills", "skills", "comma-separated directories to discover */SKILL.md (empty to disable)")
		mcpConfig    = flag.String("mcp", "", "optional path to mcp.json for bridging external stdio/HTTP MCP servers")
		sessionPath  = flag.String("session", "", "optional JSONL file path for append-only session persistence & resume")
		envPath      = flag.String("env", ".env", "path to .env file")
		maxSteps     = flag.Int("max-steps", 12, "max model steps per user turn")
		budget       = flag.Float64("budget", 100_000, "max weighted token budget per turn")
		autoCompact  = flag.Int("auto-compact", 0, "auto-compact context threshold in tokens (0 = manual /compact only)")
		oneShot      = flag.String("p", "", "run a single prompt non-interactively and exit")
	)
	flag.Parse()

	if err := provider.LoadEnvFile(*envPath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: load env %s: %v\n", *envPath, err)
	}
	envCfg := provider.ReadEnvConfig()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := provider.NewFromSpec(ctx, *providerSpec, envCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init provider %q failed: %v\n", *providerSpec, err)
		os.Exit(1)
	}

	artifacts, err := tool.NewArtifactStore("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "init artifact store failed: %v\n", err)
		os.Exit(1)
	}

	// 1. 按固定顺序注册本地工具，保护 LLM Prefix Cache
	reg := tool.NewRegistry()
	guardCfg := tool.DefaultOutputGuardConfig()
	for _, def := range []tool.ToolDef{
		tool.NewRGSearchTool(*rootDir),
		tool.NewReadFileTool(*rootDir),
		tool.NewWriteFileTool(*rootDir),
		tool.NewExecTool(*rootDir),
	} {
		if err := reg.RegisterWithGuard(def, artifacts, guardCfg); err != nil {
			fmt.Fprintf(os.Stderr, "register tool %q failed: %v\n", def.Name, err)
			os.Exit(1)
		}
	}
	if err := reg.Register(tool.NewReadArtifactTool(artifacts)); err != nil {
		fmt.Fprintf(os.Stderr, "register read_artifact failed: %v\n", err)
		os.Exit(1)
	}

	// 2. 启动期桥接 MCP 工具（按 Server/Tool 稳定排序一次性注册，自动享有 OutputGuard/LoopGuard）
	var mcpMgr *mcp.Manager
	var mcpToolNames []string
	if strings.TrimSpace(*mcpConfig) != "" {
		dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		mcpMgr, mcpToolNames, err = mcp.LoadAndBridge(dialCtx, *mcpConfig, reg, artifacts, guardCfg)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "load mcp %q failed: %v\n", *mcpConfig, err)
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
			fmt.Fprintf(os.Stderr, "discover skills failed: %v\n", err)
			os.Exit(1)
		}
	}
	systemPrompt := defaultSystemPrompt + skill.FormatPromptSection(discoveredSkills)

	var store *agent.SessionStore
	if strings.TrimSpace(*sessionPath) != "" {
		store, err = agent.OpenSessionStore(*sessionPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open session store %q failed: %v\n", *sessionPath, err)
			os.Exit(1)
		}
	}

	sess, err := agent.NewSession(agent.SessionConfig{
		SystemPrompt: systemPrompt,
		Provider:     p,
		Registry:     reg,
		Artifacts:    artifacts,
		Store:        store,
		GuardConfig: agent.LoopGuardConfig{
			MaxSteps:          *maxSteps,
			MaxWeightedBudget: *budget,
		},
		ToolTimeout: 30 * time.Second,
		Compaction: agent.CompactionConfig{
			MaxContextTokens: *autoCompact,
		},
		OnEvent: func(ev agent.TurnEvent) {
			switch ev.Kind {
			case "step_start", "tool_calls", "tool_blocked", "guard_stop", "compacted":
				fmt.Fprintf(os.Stderr, "  [%s step=%d] %s\n", ev.Kind, ev.Step, ev.Message)
			}
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "init session failed: %v\n", err)
		os.Exit(1)
	}
	defer sess.Close()

	// 非交互单次模式（-p）
	if strings.TrimSpace(*oneShot) != "" {
		res, err := sess.RunTurn(ctx, *oneShot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(res.Answer)
		printTurnSummary(os.Stderr, sess.Provider(), res)
		return
	}

	// 交互式多轮 REPL
	fmt.Printf("pagent ready | session=%s | provider=%s (%s) | root=%s | skills=%d | mcp_tools=%d\n",
		sess.ID(), sess.Provider().Name(), sess.Provider().Model(), *rootDir, len(discoveredSkills), len(mcpToolNames))
	if len(sess.History()) > 0 {
		fmt.Printf("resumed %d message(s) from %s\n", len(sess.History()), *sessionPath)
	}
	fmt.Println("commands: /model <spec> | /skills | /tools | /usage | /history | /compact | /reset | /help | /exit")

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	for {
		fmt.Printf("\n[%s:%s]> ", sess.Provider().Name(), sess.Provider().Model())
		if !scanner.Scan() {
			fmt.Println()
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "/") {
			if handleCommand(ctx, line, sess, reg, discoveredSkills, envCfg) {
				break
			}
			continue
		}

		res, err := sess.RunTurn(ctx, line)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			continue
		}
		fmt.Printf("\n%s\n", res.Answer)
		printTurnSummary(os.Stdout, sess.Provider(), res)
	}
}

func handleCommand(
	ctx context.Context,
	line string,
	sess *agent.Session,
	reg *tool.Registry,
	skills []skill.Skill,
	envCfg provider.EnvConfig,
) (shouldExit bool) {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])

	switch cmd {
	case "/exit", "/quit":
		return true
	case "/help":
		fmt.Println("Commands:")
		fmt.Println("  /model <spec>  Hot-switch provider (e.g. responses, chat, claude, gemini, responses:gpt-6.3-astra)")
		fmt.Println("  /skills        List discovered progressive-disclosure skills")
		fmt.Println("  /tools         List all registered local + MCP tools in exact Prefix-Cache order")
		fmt.Println("  /usage         Show cumulative session token usage and cache hit ratio")
		fmt.Println("  /history       Inspect canonical message history and ProviderMeta")
		fmt.Println("  /compact       Manually compact earlier turns into a summary")
		fmt.Println("  /reset         Clear in-memory conversation history")
		fmt.Println("  /exit          Quit cleanly")
	case "/skills":
		if len(skills) == 0 {
			fmt.Println("(no skills discovered)")
			return false
		}
		for _, s := range skills {
			fmt.Printf("  - %-14s (%s): %s\n", s.Name, s.RelPath, s.Description)
		}
	case "/tools":
		for i, name := range reg.Names() {
			def, _ := reg.Get(name)
			fmt.Printf("  [%d] %-28s %s\n", i, def.Name, def.Description)
		}
	case "/model":
		if len(fields) < 2 {
			fmt.Printf("current: %s (%s)\nusage: /model <responses|chat|claude|gemini>[:model]\n",
				sess.Provider().Name(), sess.Provider().Model())
			return false
		}
		nextP, err := provider.NewFromSpec(ctx, fields[1], envCfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "switch failed: %v\n", err)
			return false
		}
		_ = sess.SwitchProvider(nextP)
		fmt.Printf("switched to %s (%s) — canonical history (%d msgs) preserved\n",
			nextP.Name(), nextP.Model(), len(sess.History()))
	case "/usage":
		u := sess.TotalUsage()
		w := provider.DefaultUsageWeights()
		fmt.Printf("session usage: in=%d (uncached=%d cache_read=%d cache_write=%d hit=%.1f%%) out=%d (reasoning=%d) weighted=%.0f\n",
			u.TotalInput(), u.UncachedInput, u.CacheRead, u.CacheWrite, u.CacheHitRatio()*100,
			u.Output, u.Reasoning, u.WeightedUnits(w))
	case "/history":
		h := sess.History()
		if len(h) == 0 {
			fmt.Println("(empty history)")
			return false
		}
		for i, m := range h {
			meta := ""
			if m.ProviderMeta != nil {
				meta = fmt.Sprintf(" [%s/%s", m.ProviderMeta.Provider, m.ProviderMeta.Model)
				if m.ProviderMeta.ResponseID != "" {
					meta += " resp=" + m.ProviderMeta.ResponseID
				}
				meta += "]"
			}
			preview := strings.ReplaceAll(m.Content, "\n", " ")
			if runes := []rune(preview); len(runes) > 48 {
				preview = string(runes[:48]) + "..."
			}
			fmt.Printf("  [%d] %-9s%s calls=%d results=%d %q\n",
				i, m.Role, meta, len(m.ToolCalls), len(m.ToolResults), preview)
		}
	case "/compact":
		res, err := sess.Compact(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "compact failed: %v\n", err)
			return false
		}
		if !res.Compacted {
			fmt.Println("nothing to compact yet (need at least 2 user turns)")
			return false
		}
		fmt.Printf("compacted %d message(s) -> active history now %d message(s)\n", res.DroppedCount, len(sess.History()))
	case "/reset":
		sess.Reset()
		fmt.Println("in-memory history cleared")
	default:
		fmt.Printf("unknown command %q (type /help)\n", cmd)
	}
	return false
}

func printTurnSummary(out *os.File, p provider.Provider, res agent.TurnResult) {
	u := res.Usage
	guardNote := ""
	if res.StoppedByGuard {
		guardNote = fmt.Sprintf(" | guard_stop=%q", res.StopReason)
	}
	fmt.Fprintf(out, "--- [%s/%s | steps=%d | in=%d (cache=%.0f%%) out=%d (reason=%d) | weighted=%.0f/%.0f%s] ---\n",
		p.Name(), p.Model(), res.Steps,
		u.TotalInput(), u.CacheHitRatio()*100, u.Output, u.Reasoning,
		res.Stats.WeightedUsed, res.Stats.BudgetLimit, guardNote)
}
