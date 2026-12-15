package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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
