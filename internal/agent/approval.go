package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// ApprovalDecision 表示人工审批决策；零值为 ApprovalDeny（Fail-Closed 安全默认）。
type ApprovalDecision int

const (
	ApprovalDeny ApprovalDecision = iota
	ApprovalAllowOnce
	ApprovalAllowSession
)

func (d ApprovalDecision) String() string {
	switch d {
	case ApprovalAllowOnce:
		return "allow_once"
	case ApprovalAllowSession:
		return "allow_session"
	default:
		return "deny"
	}
}

// ApprovalRequest 描述一次待人工确认的工具调用上下文。
type ApprovalRequest struct {
	Step            int
	Index           int // 本步骤内待审批队列的 1-based 序号
	Total           int // 本步骤内待审批队列总数
	CallID          string
	ToolName        string
	Risk            tool.RiskLevel
	Args            json.RawMessage
	Summary         string
	Preview         string
	ScopeKey        string // AllowSession 生效时记录的白名单键，例如 "write_file" 或 "exec:go test"
	CanAllowSession bool   // 高危或含 Shell 拼接符的命令禁止 AllowSession，仅允许单次确认
	ScopeBlockedWhy string // 当 CanAllowSession == false 时向用户解释原因
}

// ApprovalResponse 是审批器返回的结果，拒绝时可携带人工纠偏说明传回模型。
type ApprovalResponse struct {
	Decision ApprovalDecision
	Reason   string
}

// Approver 是可插拔的 HITL 审批接口，供 TUI 弹窗、终端交互或测试桩实现。
type Approver interface {
	Approve(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error)
}

// ApproverFunc 允许直接传入函数作为 Approver。
type ApproverFunc func(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error)

func (f ApproverFunc) Approve(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
	return f(ctx, req)
}

// AutoApprover 自动单次放行所有工具调用（对应 CLI 的 -auto-approve 开关）。
type AutoApprover struct{}

func (AutoApprover) Approve(_ context.Context, _ ApprovalRequest) (ApprovalResponse, error) {
	return ApprovalResponse{Decision: ApprovalAllowOnce}, nil
}

// DenyAllApprover 拒绝所有需要审批的工具调用（非交互无 TTY 模式的安全默认）。
type DenyAllApprover struct {
	Reason string
}

func (d DenyAllApprover) Approve(_ context.Context, req ApprovalRequest) (ApprovalResponse, error) {
	reason := strings.TrimSpace(d.Reason)
	if reason == "" {
		reason = fmt.Sprintf("non-interactive mode denied %s (%s); rerun with -auto-approve to allow", req.ToolName, req.Risk)
	}
	return ApprovalResponse{Decision: ApprovalDeny, Reason: reason}, nil
}

// ApprovalGate 负责在 PartitionCalls 与 ExecuteParallel 之间执行串行人工审批，
// 并维护会话级细粒度放行白名单（ScopeKey）。
type ApprovalGate struct {
	approver Approver
	rootDir  string

	mu      sync.RWMutex
	allowed map[string]bool
}

// NewApprovalGate 创建一个新的审批门禁；当 approver 为 nil 时门禁处于透传状态。
func NewApprovalGate(approver Approver, rootDir string) *ApprovalGate {
	return &ApprovalGate{
		approver: approver,
		rootDir:  rootDir,
		allowed:  make(map[string]bool),
	}
}

// ResetSessionAllows 清空本会话已记住的 AllowSession 白名单。
func (g *ApprovalGate) ResetSessionAllows() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.allowed = make(map[string]bool)
	g.mu.Unlock()
}

// SessionAllows 返回当前已授权的会话级白名单键（已排序）。
func (g *ApprovalGate) SessionAllows() []string {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	out := make([]string, 0, len(g.allowed))
	for k := range g.allowed {
		out = append(out, k)
	}
	g.mu.RUnlock()
	sort.Strings(out)
	return out
}

func (g *ApprovalGate) isSessionAllowed(scopeKey string) bool {
	if g == nil || scopeKey == "" {
		return false
	}
	g.mu.RLock()
	ok := g.allowed[scopeKey]
	g.mu.RUnlock()
	return ok
}

func (g *ApprovalGate) grantSessionAllow(scopeKey string) {
	if g == nil || scopeKey == "" {
		return
	}
	g.mu.Lock()
	g.allowed[scopeKey] = true
	g.mu.Unlock()
}

// ApproveCalls 对一组已通过 LoopGuard 的工具调用执行审批分流：
//   - RiskReadOnly、未知工具（留给 ExecuteParallel 返回标准 unknown_tool）、或命中会话白名单的安全调用直接放行；
//   - 其余调用按原始顺序**串行**触发 Approver，防止并发弹窗抢焦点；
//   - 被拒绝的调用合成带原 CallID 的结构化 user_denied ToolResult，不破坏 CallID 强配对。
func (g *ApprovalGate) ApproveCalls(
	ctx context.Context,
	step int,
	reg *tool.Registry,
	calls []provider.ToolCall,
) (approved []provider.ToolCall, denied []provider.ToolResult, err error) {
	if g == nil || g.approver == nil || len(calls) == 0 {
		return calls, nil, nil
	}

	type pendingItem struct {
		callIdx int
		call    provider.ToolCall
		req     ApprovalRequest
	}

	// 第一遍：筛出无需弹窗的项与需要串行确认的项，以便准确展示 Index/Total（如 1/2）。
	needsApproval := make([]pendingItem, 0, len(calls))
	autoPass := make([]bool, len(calls))

	for i, tc := range calls {
		if reg == nil {
			autoPass[i] = true
			continue
		}
		def, ok := reg.Get(tc.Name)
		if !ok {
			// 未注册工具交由 ExecuteParallel 返回标准 unknown_tool 错误，不弹窗打扰用户。
			autoPass[i] = true
			continue
		}
		risk := def.EffectiveRisk()
		if !risk.RequiresApproval() {
			autoPass[i] = true
			continue
		}

		req := buildApprovalRequest(step, tc, risk, g.rootDir)
		if req.CanAllowSession && g.isSessionAllowed(req.ScopeKey) {
			autoPass[i] = true
			continue
		}
		needsApproval = append(needsApproval, pendingItem{
			callIdx: i,
			call:    tc,
			req:     req,
		})
	}

	if len(needsApproval) == 0 {
		return calls, nil, nil
	}

	// 第二遍：串行执行人工审批；若同一批里第 1 项选了 AllowSession，第 2 项命中同一安全 ScopeKey 时直接放行。
	approvedMask := make([]bool, len(calls))
	copy(approvedMask, autoPass)
	deniedByIdx := make(map[int]provider.ToolResult)

	total := len(needsApproval)
	for pos, item := range needsApproval {
		if item.req.CanAllowSession && g.isSessionAllowed(item.req.ScopeKey) {
			approvedMask[item.callIdx] = true
			continue
		}

		item.req.Index = pos + 1
		item.req.Total = total

		resp, approveErr := g.approver.Approve(ctx, item.req)
		if approveErr != nil {
			return nil, nil, approveErr
		}

		switch resp.Decision {
		case ApprovalAllowSession:
			if item.req.CanAllowSession && item.req.ScopeKey != "" {
				g.grantSessionAllow(item.req.ScopeKey)
			}
			approvedMask[item.callIdx] = true
		case ApprovalAllowOnce:
			approvedMask[item.callIdx] = true
		default:
			deniedByIdx[item.callIdx] = makeDeniedToolResult(item.call, item.req, resp.Reason)
		}
	}

	approved = make([]provider.ToolCall, 0, len(calls))
	denied = make([]provider.ToolResult, 0, len(deniedByIdx))
	for i, tc := range calls {
		if approvedMask[i] {
			approved = append(approved, tc)
		} else if tr, ok := deniedByIdx[i]; ok {
			denied = append(denied, tr)
		}
	}
	return approved, denied, nil
}

type deniedToolErrorPayload struct {
	Error     string `json:"error"`
	Message   string `json:"message"`
	Reason    string `json:"reason,omitempty"`
	Retryable bool   `json:"retryable"`
	Hint      string `json:"hint"`
}

func makeDeniedToolResult(tc provider.ToolCall, req ApprovalRequest, reason string) provider.ToolResult {
	reason = strings.TrimSpace(reason)
	msg := fmt.Sprintf("user denied %s", req.Summary)
	hint := "respect the user's decision; do not retry the same action without asking, propose a safer alternative or ask for clarification"
	if reason != "" {
		hint = "follow the user's feedback in reason before taking another action"
	}
	b, err := json.Marshal(deniedToolErrorPayload{
		Error:     "user_denied",
		Message:   msg,
		Reason:    reason,
		Retryable: false,
		Hint:      hint,
	})
	content := string(b)
	if err != nil {
		content = fmt.Sprintf(`{"error":"user_denied","message":%q,"retryable":false}`, msg)
	}
	return provider.ToolResult{
		CallID:   tc.ID,
		ToolName: tc.Name,
		Content:  content,
		IsError:  true,
	}
}

func buildApprovalRequest(step int, tc provider.ToolCall, risk tool.RiskLevel, rootDir string) ApprovalRequest {
	req := ApprovalRequest{
		Step:            step,
		CallID:          tc.ID,
		ToolName:        tc.Name,
		Risk:            risk,
		Args:            tc.Arguments,
		Summary:         tc.Name,
		ScopeKey:        tc.Name,
		CanAllowSession: true,
	}

	switch tc.Name {
	case "exec":
		var in struct {
			Command string `json:"command"`
			Workdir string `json:"workdir"`
		}
		if err := json.Unmarshal(tc.Arguments, &in); err == nil {
			cmd := strings.TrimSpace(in.Command)
			wd := strings.TrimSpace(in.Workdir)
			if wd == "" {
				wd = "."
			}
			req.Summary = fmt.Sprintf("exec: %s", truncatePreviewLine(cmd, 90))
			scopeKey, canSession, why := inspectExecCommand(cmd)
			req.ScopeKey = scopeKey
			req.CanAllowSession = canSession
			req.ScopeBlockedWhy = why

			var b strings.Builder
			fmt.Fprintf(&b, "workdir : %s\n", wd)
			fmt.Fprintf(&b, "command : %s", cmd)
			if !canSession && why != "" {
				fmt.Fprintf(&b, "\nwarning : %s (per-call confirmation required)", why)
			}
			req.Preview = b.String()
			return req
		}
		req.CanAllowSession = false
		req.ScopeKey = ""
		req.ScopeBlockedWhy = "invalid exec arguments"

	case "write_file":
		var in struct {
			Path    string `json:"path"`
			Content string `json:"content"`
			Append  bool   `json:"append"`
		}
		if err := json.Unmarshal(tc.Arguments, &in); err == nil {
			mode := "overwrite"
			if in.Append {
				mode = "append"
			}
			newLines := countLines(in.Content)
			existingNote := "new file"
			if rootDir != "" && strings.TrimSpace(in.Path) != "" {
				candidate := in.Path
				if !filepath.IsAbs(candidate) {
					candidate = filepath.Join(rootDir, candidate)
				}
				if data, statErr := os.ReadFile(candidate); statErr == nil {
					existingNote = fmt.Sprintf("existing %d lines / %d bytes", countLines(string(data)), len(data))
				}
			}
			req.Summary = fmt.Sprintf("write_file: %s (%s, %d lines)", in.Path, mode, newLines)
			req.ScopeKey = "write_file"
			req.CanAllowSession = true
			req.Preview = buildWriteFilePreview(in.Path, mode, existingNote, in.Content)
			return req
		}
	}

	req.Preview = formatArgsPreview(tc.Arguments, 8, 480)
	return req
}

func buildWriteFilePreview(path, mode, existingNote, content string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "path    : %s (%s · %s -> %d lines / %d bytes)",
		path, mode, existingNote, countLines(content), len(content))
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	maxLines := 6
	if len(lines) > 0 {
		b.WriteString("\npreview :")
		limit := len(lines)
		if limit > maxLines {
			limit = maxLines
		}
		for i := 0; i < limit; i++ {
			fmt.Fprintf(&b, "\n  %2d | %s", i+1, truncatePreviewLine(lines[i], 96))
		}
		if len(lines) > maxLines {
			fmt.Fprintf(&b, "\n  ... (+%d more line(s))", len(lines)-maxLines)
		}
	}
	return b.String()
}

func formatArgsPreview(raw json.RawMessage, maxLines, maxChars int) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "{}"
	}
	var pretty bytes.Buffer
	text := string(trimmed)
	if err := json.Indent(&pretty, trimmed, "", "  "); err == nil {
		text = pretty.String()
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("... (+%d more line(s))", len(lines)-maxLines))
	}
	out := strings.Join(lines, "\n")
	if len([]rune(out)) > maxChars {
		out = truncatePreviewLine(out, maxChars)
	}
	return out
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func truncatePreviewLine(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(r[:maxRunes-1]) + "…"
}

// inspectExecCommand 对 shell 命令做静态安全分类，决定是否允许 AllowSession 及对应 ScopeKey：
//  1. 凡包含任何 Shell 拼接/管道/重定向/子 Shell/后台/多行元字符（&& || ; | > < ` $( & \n），
//     一律禁止 AllowSession，彻底杜绝 "go test ./... && rm -rf /" 绕过会话白名单；
//  2. 凡前缀带环境变量赋值（如 PATH=... cmd）或命中高危/动态执行命令，一律禁止 AllowSession；
//  3. 仅对已知安全的单命令前缀生成细粒度 ScopeKey（如 "exec:go test"、"exec:git status"）。
func inspectExecCommand(cmd string) (scopeKey string, canAllowSession bool, blockedWhy string) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return "", false, "empty command"
	}

	// 检查 Shell 组合、重定向、命令替换与多行元字符（保守策略：即使在引号内出现反引号/$() 也拦截）。
	for _, bad := range []struct {
		token string
		desc  string
	}{
		{"\n", "multiline shell script"},
		{"\r", "multiline shell script"},
		{"&&", "shell command chaining (&&)"},
		{"||", "shell command chaining (||)"},
		{";", "shell command separator (;)"},
		{"|", "shell pipeline (|)"},
		{"`", "backtick command substitution"},
		{"$(", "command substitution ($())"},
		{"<(", "process substitution"},
		{">(", "process substitution"},
		{">", "output redirection (>)"},
		{"<", "input redirection (<)"},
		{"&", "background/fd operator (&)"},
	} {
		if strings.Contains(trimmed, bad.token) {
			return "", false, bad.desc
		}
	}

	tokens, ok := splitSimpleShellWords(trimmed)
	if !ok || len(tokens) == 0 {
		return "", false, "complex or unclosed shell quoting"
	}

	// 拒绝前置环境变量覆写（如 PATH=/tmp cmd、LD_PRELOAD=... cmd）进入会话白名单。
	if strings.Contains(tokens[0], "=") && !strings.HasPrefix(tokens[0], "-") {
		return "", false, "environment variable override before command"
	}

	bin := filepath.Base(tokens[0])

	// 永远不允许 AllowSession 的高危 / 破坏性 / 任意代码执行封装器命令
	switch bin {
	case "rm", "rmdir", "sudo", "su", "doas", "dd", "mkfs", "fdisk", "diskutil",
		"shutdown", "reboot", "halt", "kill", "killall", "pkill",
		"chmod", "chown", "chgrp", "mv", "cp", "ln", "tee", "truncate", "shred",
		"sh", "bash", "zsh", "fish", "dash", "ksh", "csh", "tcsh", "eval", "exec",
		"env", "xargs", "nohup", "timeout", "osascript", "open",
		"python", "python3", "node", "ruby", "perl", "php", "awk", "sed",
		"curl", "wget", "ssh", "scp", "rsync", "sftp", "nc", "ncat", "netcat", "telnet", "ftp":
		return "", false, fmt.Sprintf("high-risk or dynamic command %q", bin)
	}

	// 多子命令工具：按子命令做精确白名单控制
	switch bin {
	case "git":
		if len(tokens) < 2 {
			return "", false, "git requires an explicit safe subcommand"
		}
		sub := tokens[1]
		switch sub {
		case "status", "diff", "log", "show", "rev-parse", "ls-files", "grep", "blame":
			return "exec:git " + sub, true, ""
		default:
			return "", false, fmt.Sprintf("mutating git subcommand %q", sub)
		}

	case "go":
		if len(tokens) < 2 {
			return "", false, "go requires an explicit safe subcommand"
		}
		sub := tokens[1]
		for _, tok := range tokens[2:] {
			if tok == "-exec" || strings.HasPrefix(tok, "-exec=") || tok == "-toolexec" || strings.HasPrefix(tok, "-toolexec=") {
				return "", false, fmt.Sprintf("go flag %q executes arbitrary binaries", tok)
			}
		}
		switch sub {
		case "test", "vet", "build", "list", "doc", "env", "version":
			return "exec:go " + sub, true, ""
		default:
			return "", false, fmt.Sprintf("go subcommand %q executes or modifies external state", sub)
		}

	case "cargo":
		if len(tokens) < 2 {
			return "", false, "cargo requires an explicit subcommand"
		}
		sub := tokens[1]
		switch sub {
		case "test", "check", "clippy", "build", "fmt", "metadata":
			return "exec:cargo " + sub, true, ""
		default:
			return "", false, fmt.Sprintf("cargo subcommand %q", sub)
		}

	case "npm", "pnpm", "yarn", "bun":
		if len(tokens) < 2 {
			return "", false, bin + " requires an explicit subcommand"
		}
		sub := tokens[1]
		switch sub {
		case "test", "lint", "typecheck":
			return "exec:" + bin + " " + sub, true, ""
		default:
			return "", false, fmt.Sprintf("%s subcommand %q", bin, sub)
		}

	case "docker", "kubectl":
		if len(tokens) < 2 {
			return "", false, bin + " requires an explicit subcommand"
		}
		sub := tokens[1]
		switch sub {
		case "ps", "logs", "images", "get", "describe", "version":
			return "exec:" + bin + " " + sub, true, ""
		default:
			return "", false, fmt.Sprintf("mutating %s subcommand %q", bin, sub)
		}

	case "find":
		for _, tok := range tokens[1:] {
			switch tok {
			case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprintf":
				return "", false, fmt.Sprintf("find flag %q has side effects", tok)
			}
		}
		return "exec:find", true, ""
	}

	// 已知安全的单命令（只读检查/测试运行器）允许按命令名粒度放行，其余未知二进制保守要求单次确认。
	switch bin {
	case "gofmt":
		for _, tok := range tokens[1:] {
			if tok == "-w" || strings.HasPrefix(tok, "-w") {
				return "", false, "gofmt -w modifies files in place"
			}
		}
		return "exec:gofmt", true, ""
	case "ls", "pwd", "rg", "grep", "egrep", "fgrep", "cat", "head", "tail", "wc",
		"stat", "file", "which", "date", "uname", "tree", "diff", "sort", "uniq", "cut",
		"pytest", "jest", "vitest", "golangci-lint", "echo", "printf", "true", "false":
		return "exec:" + bin, true, ""
	default:
		return "", false, fmt.Sprintf("unclassified command %q", bin)
	}
}

// splitSimpleShellWords 极简按空白和单/双引号切分单条命令；遇到未闭合引号返回 ok=false。
func splitSimpleShellWords(s string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if ch == '\\' && !inSingle {
			escaped = true
			hasToken = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble && (ch == ' ' || ch == '\t') {
			if hasToken {
				words = append(words, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	if escaped || inSingle || inDouble {
		return nil, false
	}
	if hasToken {
		words = append(words, cur.String())
	}
	return words, true
}
