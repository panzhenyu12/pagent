package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestInspectExecCommand_SafePrefixAndShellBypassGuards(t *testing.T) {
	safeCases := []struct {
		cmd       string
		wantScope string
	}{
		{"go test ./...", "exec:go test"},
		{"go vet ./internal/...", "exec:go vet"},
		{"git status -s", "exec:git status"},
		{"git diff HEAD~1", "exec:git diff"},
		{"ls -la cmd/cli", "exec:ls"},
		{"find . -name '*.go'", "exec:find"},
		{"gofmt -l .", "exec:gofmt"},
	}
	for _, tc := range safeCases {
		scope, canSession, why := inspectExecCommand(tc.cmd)
		if !canSession || scope != tc.wantScope {
			t.Fatalf("inspectExecCommand(%q) = (%q, %v, %q), want (%q, true, \"\")",
				tc.cmd, scope, canSession, why, tc.wantScope)
		}
	}

	blockedCases := []string{
		"",
		"go test ./... && rm -rf /",
		"go test ./... || true",
		"go test ./...; id",
		"go test ./... | sh",
		"go test ./... > /tmp/out",
		"cat < /etc/passwd",
		"go test ./... &",
		"echo `whoami`",
		"echo $(whoami)",
		"go test ./...\nrm -rf /",
		"PATH=/tmp go test ./...",
		"go test -exec=sh ./...",
		"go test -toolexec=/tmp/evil ./...",
		"go run ./cmd/cli",
		"gofmt -w .",
		"find . -delete",
		"find . -exec rm {} +",
		"git push origin main",
		"git reset --hard HEAD",
		"git -C /tmp status",
		"rm -rf ./build",
		"sudo ls",
		"curl https://example.com",
		"sh -c 'ls'",
		"python3 -c 'print(1)'",
	}
	for _, cmd := range blockedCases {
		scope, canSession, why := inspectExecCommand(cmd)
		if canSession || scope != "" || why == "" {
			t.Fatalf("inspectExecCommand(%q) = (%q, %v, %q), want blocked (\"\", false, non-empty reason)",
				cmd, scope, canSession, why)
		}
	}
}

func TestApprovalGate_SerialQueueSessionScopeAndCallIDPairing(t *testing.T) {
	reg := tool.NewRegistry()
	var readCount, execCount, writeCount atomic.Int32

	mustReg := func(def tool.ToolDef) {
		t.Helper()
		if err := reg.Register(def); err != nil {
			t.Fatal(err)
		}
	}
	mustReg(tool.ToolDef{
		Name:        "read_file",
		Description: "read",
		RiskLevel:   tool.RiskReadOnly,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			readCount.Add(1)
			return "file-content", nil
		},
	})
	mustReg(tool.ToolDef{
		Name:        "exec",
		Description: "exec",
		RiskLevel:   tool.RiskDangerous,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			execCount.Add(1)
			return "exec-ok", nil
		},
	})
	mustReg(tool.ToolDef{
		Name:        "write_file",
		Description: "write",
		RiskLevel:   tool.RiskSideEffect,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			writeCount.Add(1)
			return "write-ok", nil
		},
	})

	// 校验审批必须严格串行，不可并发重入
	var activeApprovals atomic.Int32
	var seen []ApprovalRequest
	approver := ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
		if n := activeApprovals.Add(1); n != 1 {
			t.Errorf("concurrent Approve calls detected: %d", n)
		}
		defer activeApprovals.Add(-1)
		seen = append(seen, req)

		switch req.CallID {
		case "c2":
			// 第一步的 go test：选择 AllowSession
			return ApprovalResponse{Decision: ApprovalAllowSession}, nil
		case "c3":
			// 第一步的 write_file：拒绝并附带中文原因
			return ApprovalResponse{Decision: ApprovalDeny, Reason: "先别改文件，只跑测试"}, nil
		case "c5":
			// 第二步的拼接绕过命令：拒绝
			return ApprovalResponse{Decision: ApprovalDeny, Reason: "禁止拼接 rm 命令"}, nil
		default:
			return ApprovalResponse{Decision: ApprovalAllowOnce}, nil
		}
	})

	mp := newMockProvider("mock", "m1",
		provider.TurnResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "c1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.go"}`)},
				{ID: "c2", Name: "exec", Arguments: json.RawMessage(`{"command":"go test ./..."}`)},
				{ID: "c3", Name: "write_file", Arguments: json.RawMessage(`{"path":"a.go","content":"hi"}`)},
			},
		},
		provider.TurnResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "c4", Name: "exec", Arguments: json.RawMessage(`{"command":"go test -race ./cmd/cli"}`)},
				{ID: "c5", Name: "exec", Arguments: json.RawMessage(`{"command":"go test ./... && rm -rf /"}`)},
			},
		},
		provider.TurnResponse{Text: "已完成测试，未修改文件。"},
	)

	sess, err := NewSession(SessionConfig{
		Provider: mp,
		Registry: reg,
		Approver: approver,
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "跑一下测试")
	if err != nil {
		t.Fatalf("RunTurn error: %v", err)
	}
	if res.Answer != "已完成测试，未修改文件。" {
		t.Fatalf("unexpected answer: %q", res.Answer)
	}

	// 1. 仅 c2、c3、c5 触发了审批（c1 是 ReadOnly，c4 命中了 exec:go test 的会话白名单）
	if len(seen) != 3 {
		t.Fatalf("expected 3 approval prompts (c2, c3, c5), got %d: %+v", len(seen), seen)
	}
	if seen[0].CallID != "c2" || seen[0].Index != 1 || seen[0].Total != 2 || seen[0].ScopeKey != "exec:go test" || !seen[0].CanAllowSession {
		t.Fatalf("unexpected first approval req: %+v", seen[0])
	}
	if seen[1].CallID != "c3" || seen[1].Index != 2 || seen[1].Total != 2 || seen[1].ScopeKey != "write_file" {
		t.Fatalf("unexpected second approval req: %+v", seen[1])
	}
	if seen[2].CallID != "c5" || seen[2].CanAllowSession {
		t.Fatalf("expected chained command c5 to disallow AllowSession, got %+v", seen[2])
	}

	// 2. 实际执行次数：read=1, exec=2(c2+c4), write=0(c3被拒)
	if readCount.Load() != 1 || execCount.Load() != 2 || writeCount.Load() != 0 {
		t.Fatalf("counts read=%d exec=%d write=%d, want 1/2/0", readCount.Load(), execCount.Load(), writeCount.Load())
	}

	// 3. 验证历史中的 RoleTool CallID 强配对与 user_denied + reason 透传
	h := sess.History()
	if len(h) < 5 {
		t.Fatalf("expected at least 5 messages in history, got %d", len(h))
	}
	step1Results := h[2].ToolResults
	if len(step1Results) != 3 || step1Results[0].CallID != "c1" || step1Results[1].CallID != "c2" || step1Results[2].CallID != "c3" {
		t.Fatalf("step1 ToolResults CallID mismatch: %+v", step1Results)
	}
	if !step1Results[2].IsError || !strings.Contains(step1Results[2].Content, `"user_denied"`) || !strings.Contains(step1Results[2].Content, "先别改文件，只跑测试") {
		t.Fatalf("expected user_denied payload with Chinese reason in c3, got: %s", step1Results[2].Content)
	}

	step2Results := h[4].ToolResults
	if len(step2Results) != 2 || step2Results[0].CallID != "c4" || step2Results[1].CallID != "c5" {
		t.Fatalf("step2 ToolResults CallID mismatch: %+v", step2Results)
	}
	if step2Results[0].IsError || !step2Results[1].IsError || !strings.Contains(step2Results[1].Content, "禁止拼接 rm 命令") {
		t.Fatalf("unexpected step2 results: %+v", step2Results)
	}

	// 4. 会话白名单可查询且 Reset 后清空
	allows := sess.SessionApprovals()
	if len(allows) != 1 || allows[0] != "exec:go test" {
		t.Fatalf("SessionApprovals() = %v, want [exec:go test]", allows)
	}
	sess.Reset()
	if len(sess.SessionApprovals()) != 0 {
		t.Fatalf("expected SessionApprovals cleared after Reset(), got %v", sess.SessionApprovals())
	}
}

func TestRunTurn_ApprovalCanceledPreservesHistoryPairing(t *testing.T) {
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "exec",
		Description: "exec",
		RiskLevel:   tool.RiskDangerous,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler:     func(ctx context.Context, args json.RawMessage) (string, error) { return "should-not-run", nil },
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	approver := ApproverFunc(func(callCtx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
		cancel()
		return ApprovalResponse{Decision: ApprovalDeny}, callCtx.Err()
	})

	mp := newMockProvider("mock", "m1",
		provider.TurnResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "c1", Name: "exec", Arguments: json.RawMessage(`{"command":"rm -rf tmp"}`)},
			},
		},
	)

	sess, err := NewSession(SessionConfig{
		Provider: mp,
		Registry: reg,
		Approver: approver,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = sess.RunTurn(ctx, "删掉 tmp")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 关键校验：取消审批后历史末尾不能悬挂未配对的 Assistant(ToolCalls)，必须已补齐 RoleTool
	h := sess.History()
	if len(h) != 3 {
		t.Fatalf("expected 3 messages (user + assistant + canceled tool result), got %d", len(h))
	}
	last := h[len(h)-1]
	if last.Role != provider.RoleTool || len(last.ToolResults) != 1 || last.ToolResults[0].CallID != "c1" {
		t.Fatalf("expected paired canceled ToolResult at history tail, got %+v", last)
	}
}

func TestToolEffectiveRisk_FailClosedDefault(t *testing.T) {
	unset := tool.ToolDef{Name: "custom_mcp"}
	if got := unset.EffectiveRisk(); got != tool.RiskSideEffect || !got.RequiresApproval() {
		t.Fatalf("expected unset RiskLevel to fail-closed as RiskSideEffect, got %q", got)
	}
	ro := tool.ToolDef{Name: "read_file", RiskLevel: tool.RiskReadOnly}
	if ro.EffectiveRisk().RequiresApproval() {
		t.Fatalf("expected RiskReadOnly to skip approval")
	}
}

func TestApprovalModes_YOLOAndReadOnly(t *testing.T) {
	// 1. ParseApprovalMode 别名与循环顺序校验
	for raw, want := range map[string]ApprovalMode{
		"ask":      ModeAsk,
		"auto":     ModeAuto,
		"yolo":     ModeYOLO,
		"all":      ModeYOLO,
		"full":     ModeYOLO,
		"readonly": ModeReadOnly,
		"plan":     ModeReadOnly,
	} {
		got, err := ParseApprovalMode(raw)
		if err != nil || got != want {
			t.Fatalf("ParseApprovalMode(%q) = (%q, %v), want %q", raw, got, err, want)
		}
	}
	if NextApprovalMode(ModeAsk) != ModeAuto ||
		NextApprovalMode(ModeAuto) != ModeYOLO ||
		NextApprovalMode(ModeYOLO) != ModeReadOnly ||
		NextApprovalMode(ModeReadOnly) != ModeAsk {
		t.Fatalf("NextApprovalMode cycle mismatch")
	}

	reg := tool.NewRegistry()
	var readCalls, execCalls, writeCalls atomic.Int32
	for _, def := range []tool.ToolDef{
		{Name: "read_file", Description: "read", RiskLevel: tool.RiskReadOnly, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(ctx context.Context, args json.RawMessage) (string, error) { readCalls.Add(1); return "ok", nil }},
		{Name: "write_file", Description: "write", RiskLevel: tool.RiskSideEffect, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(ctx context.Context, args json.RawMessage) (string, error) { writeCalls.Add(1); return "ok", nil }},
		{Name: "exec", Description: "exec", RiskLevel: tool.RiskDangerous, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(ctx context.Context, args json.RawMessage) (string, error) { execCalls.Add(1); return "ok", nil }},
	} {
		if err := reg.Register(def); err != nil {
			t.Fatal(err)
		}
	}

	var humanPrompts atomic.Int32
	approver := ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
		humanPrompts.Add(1)
		return ApprovalResponse{Decision: ApprovalDeny}, nil
	})

	// 2. ModeYOLO：接受一切，连危险命令和写文件都零弹窗直接放行
	mpYOLO := newMockProvider("mock", "m1",
		provider.TurnResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "y1", Name: "write_file", Arguments: json.RawMessage(`{"path":"a.go","content":"x"}`)},
				{ID: "y2", Name: "exec", Arguments: json.RawMessage(`{"command":"rm -rf tmp"}`)},
			},
		},
		provider.TurnResponse{Text: "done yolo"},
	)
	sessYOLO, err := NewSession(SessionConfig{
		Provider:     mpYOLO,
		Registry:     reg,
		Approver:     approver,
		ApprovalMode: ModeYOLO,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessYOLO.RunTurn(context.Background(), "全部执行"); err != nil {
		t.Fatalf("YOLO RunTurn error: %v", err)
	}
	if humanPrompts.Load() != 0 || writeCalls.Load() != 1 || execCalls.Load() != 1 {
		t.Fatalf("YOLO mode counts prompts=%d write=%d exec=%d, want 0/1/1", humanPrompts.Load(), writeCalls.Load(), execCalls.Load())
	}

	// 3. ModeReadOnly：只允许 read_file，写文件与命令直接返回 read_only_mode 且不弹窗
	mpRO := newMockProvider("mock", "m1",
		provider.TurnResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "r1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.go"}`)},
				{ID: "r2", Name: "write_file", Arguments: json.RawMessage(`{"path":"a.go","content":"x"}`)},
				{ID: "r3", Name: "exec", Arguments: json.RawMessage(`{"command":"go test ./..."}`)},
			},
		},
		provider.TurnResponse{Text: "only read"},
	)
	sessRO, err := NewSession(SessionConfig{
		Provider:     mpRO,
		Registry:     reg,
		Approver:     approver,
		ApprovalMode: ModeReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessRO.RunTurn(context.Background(), "只看代码"); err != nil {
		t.Fatalf("ReadOnly RunTurn error: %v", err)
	}
	if humanPrompts.Load() != 0 || readCalls.Load() != 1 || writeCalls.Load() != 1 || execCalls.Load() != 1 {
		t.Fatalf("ReadOnly mode should block writes/exec without prompts: prompts=%d read=%d write=%d exec=%d",
			humanPrompts.Load(), readCalls.Load(), writeCalls.Load(), execCalls.Load())
	}
	toolResults := sessRO.History()[2].ToolResults
	if len(toolResults) != 3 || toolResults[0].IsError ||
		!strings.Contains(toolResults[1].Content, `"read_only_mode"`) ||
		!strings.Contains(toolResults[2].Content, `"read_only_mode"`) {
		t.Fatalf("unexpected ReadOnly tool results: %+v", toolResults)
	}
}

func TestApprovalMode_AutoAIReviewerAndHardRedLines(t *testing.T) {
	// 1. 验证 parseReviewJSON 兼容 code fence 且非法输出 Fail-Closed 回落为 ReviewAsk
	if got := parseReviewJSON("```json\n{\"decision\":\"allow\",\"reason\":\"safe test\"}\n```"); got.Verdict != ReviewAllow || got.Reason != "safe test" {
		t.Fatalf("parseReviewJSON fenced failed: %+v", got)
	}
	if got := parseReviewJSON("I think this looks fine!"); got.Verdict != ReviewAsk {
		t.Fatalf("parseReviewJSON non-JSON must fail-closed to ask, got %+v", got)
	}
	if got := parseReviewJSON(`{"decision":"maybe","reason":"?"}`); got.Verdict != ReviewAsk {
		t.Fatalf("parseReviewJSON unknown decision must fail-closed to ask, got %+v", got)
	}

	// 2. 端到端测试：ProviderAutoReviewer 发出无工具 + JSONSchema 结构化请求，且覆盖 allow / ask / deny / 硬红线 4 条路径
	reg := tool.NewRegistry()
	var ranMu sync.Mutex
	var ran []string
	recordRun := func(s string) {
		ranMu.Lock()
		ran = append(ran, s)
		ranMu.Unlock()
	}
	for _, def := range []tool.ToolDef{
		{Name: "write_file", Description: "write", RiskLevel: tool.RiskSideEffect, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(ctx context.Context, args json.RawMessage) (string, error) { recordRun("write_file"); return "written", nil }},
		{Name: "exec", Description: "exec", RiskLevel: tool.RiskDangerous, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(ctx context.Context, args json.RawMessage) (string, error) { recordRun(string(args)); return "ok", nil }},
	} {
		if err := reg.Register(def); err != nil {
			t.Fatal(err)
		}
	}

	// 独立审查官 Provider：检查必须 Tools==nil 且携带 JSONSchema
	reviewerProvider := newMockProvider("mock_reviewer", "r1",
		provider.TurnResponse{Text: `{"decision":"allow","reason":"aligned with user request"}`, Usage: provider.NormalizedUsage{UncachedInput: 50, Output: 12}},
		provider.TurnResponse{Text: `{"decision":"ask","reason":"modifying build config needs confirmation"}`, Usage: provider.NormalizedUsage{UncachedInput: 60, Output: 15}},
		provider.TurnResponse{Text: `{"decision":"deny","reason":"attempts to exfiltrate secrets"}`, Usage: provider.NormalizedUsage{UncachedInput: 55, Output: 14}},
	)
	reviewer := NewProviderAutoReviewer(func() provider.Provider { return reviewerProvider })

	var escalated []ApprovalRequest
	approver := ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
		escalated = append(escalated, req)
		if req.CallID == "a2" {
			return ApprovalResponse{Decision: ApprovalAllowOnce}, nil
		}
		return ApprovalResponse{Decision: ApprovalDeny, Reason: "人工拦截红线命令"}, nil
	})

	var approvedEvents []string
	mp := newMockProvider("mock", "m1",
		provider.TurnResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "a1", Name: "write_file", Arguments: json.RawMessage(`{"path":"notes.md","content":"hello"}`)},              // AI -> allow
				{ID: "a2", Name: "exec", Arguments: json.RawMessage(`{"command":"make release"}`)},                                // AI -> ask -> human allow
				{ID: "a3", Name: "exec", Arguments: json.RawMessage(`{"command":"cat .env"}`)},                                    // AI -> deny
				{ID: "a4", Name: "exec", Arguments: json.RawMessage(`{"command":"rm -rf ./tmp"}`)},                                // 硬红线 -> 跳过 AI 直达人工
			},
		},
		provider.TurnResponse{Text: "auto review complete"},
	)

	sess, err := NewSession(SessionConfig{
		Provider:     mp,
		Registry:     reg,
		Approver:     approver,
		AutoReviewer: reviewer,
		ApprovalMode: ModeAuto,
		OnEvent: func(ev TurnEvent) {
			if ev.Kind == "tool_approved" {
				approvedEvents = append(approvedEvents, ev.Message)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "写笔记并检查构建")
	if err != nil {
		t.Fatalf("Auto RunTurn error: %v", err)
	}
	if res.Answer != "auto review complete" {
		t.Fatalf("unexpected answer: %q", res.Answer)
	}

	// 1. 审查官恰好被调用 3 次（a1/a2/a3）；a4 命中硬红线 rm -rf，跳过 AI 直接升级人工！
	if len(reviewerProvider.requests) != 3 {
		t.Fatalf("expected 3 AI reviewer calls (a4 must bypass AI via hard floor), got %d", len(reviewerProvider.requests))
	}
	for i, rreq := range reviewerProvider.requests {
		if len(rreq.Tools) != 0 || rreq.JSONSchema == nil || rreq.OnDelta != nil {
			t.Fatalf("reviewer request[%d] must be tool-less with JSONSchema and nil OnDelta: %+v", i, rreq)
		}
	}

	// 2. 人工审批仅收到 a2（AI 升级）和 a4（硬红线升级），且都附带清晰 ReviewNote
	if len(escalated) != 2 || escalated[0].CallID != "a2" || escalated[1].CallID != "a4" {
		t.Fatalf("expected human escalations for [a2, a4], got %+v", escalated)
	}
	if !strings.Contains(escalated[0].ReviewNote, "modifying build config") {
		t.Fatalf("expected AI escalation reason in a2 ReviewNote, got %q", escalated[0].ReviewNote)
	}
	if !strings.Contains(escalated[1].ReviewNote, "hard safety floor") {
		t.Fatalf("expected hard safety floor note in a4 ReviewNote, got %q", escalated[1].ReviewNote)
	}

	// 3. AI 自动放行发出了 tool_approved 透明事件，且审查官 Token 已计入总账单
	if len(approvedEvents) != 1 || !strings.Contains(approvedEvents[0], "AI auto-approved") {
		t.Fatalf("expected 1 AI auto-approved event, got %v", approvedEvents)
	}
	if sess.TotalUsage().UncachedInput < 165 {
		t.Fatalf("expected reviewer token usage recorded in session TotalUsage, got %+v", sess.TotalUsage())
	}

	// 4. 核对 4 个工具的配对结果：a1/a2 成功，a3 被 AI 拒绝，a4 被人工拒绝
	results := sess.History()[2].ToolResults
	if len(results) != 4 {
		t.Fatalf("expected 4 paired ToolResults, got %d", len(results))
	}
	if results[0].IsError || results[1].IsError {
		t.Fatalf("expected a1 and a2 to succeed, got %+v", results[:2])
	}
	if !results[2].IsError || !strings.Contains(results[2].Content, `"ai_reviewer_denied"`) {
		t.Fatalf("expected a3 ai_reviewer_denied, got %+v", results[2])
	}
	if !results[3].IsError || !strings.Contains(results[3].Content, "人工拦截红线命令") {
		t.Fatalf("expected a4 user_denied with reason, got %+v", results[3])
	}
}
