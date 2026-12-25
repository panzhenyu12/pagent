package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// mockProvider 按预设脚本回放 TurnResponse，并完整记录每次收到的 TurnRequest 供断言。
type mockProvider struct {
	name      string
	model     string
	mu        sync.Mutex
	responses []provider.TurnResponse
	requests  []provider.TurnRequest
}

func newMockProvider(name, model string, responses ...provider.TurnResponse) *mockProvider {
	return &mockProvider{
		name:      name,
		model:     model,
		responses: responses,
	}
}

func (m *mockProvider) Name() string  { return m.name }
func (m *mockProvider) Model() string { return m.model }

func (m *mockProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 深拷贝 Messages 和 Tools，避免后续会话追加影响已记录的请求快照
	reqCopy := provider.TurnRequest{
		SystemPrompt:   req.SystemPrompt,
		MaxTokens:      req.MaxTokens,
		JSONSchema:     req.JSONSchema,
		DisableToolUse: req.DisableToolUse,
	}
	if req.Temperature != nil {
		temperature := *req.Temperature
		reqCopy.Temperature = &temperature
	}
	if len(req.Messages) > 0 {
		reqCopy.Messages = make([]provider.Message, len(req.Messages))
		copy(reqCopy.Messages, req.Messages)
	}
	if len(req.Tools) > 0 {
		reqCopy.Tools = make([]provider.ToolSpec, len(req.Tools))
		copy(reqCopy.Tools, req.Tools)
	}
	m.requests = append(m.requests, reqCopy)

	if len(m.responses) == 0 {
		return provider.TurnResponse{}, fmt.Errorf("mockProvider %s/%s out of scripted responses", m.name, m.model)
	}
	resp := m.responses[0]
	m.responses = m.responses[1:]
	return resp, nil
}

func TestRunTurn_MultiStepParallelToolsAndStableToolOrder(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep (rg) not installed in test environment")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "auth.md"), []byte("line1\nauth_gateway_timeout: 30s\nretry: 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := tool.NewRegistry()
	if err := reg.Register(tool.NewRGSearchTool(root)); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(tool.NewReadFileTool(root)); err != nil {
		t.Fatal(err)
	}

	mp := newMockProvider("mock", "mock-v1",
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls: []provider.ToolCall{
				{ID: "call_rg", Name: "rg_search", Arguments: json.RawMessage(`{"pattern":"timeout"}`)},
				{ID: "call_read", Name: "read_file", Arguments: json.RawMessage(`{"path":"auth.md","start_line":1,"end_line":3}`)},
			},
			Usage: provider.NormalizedUsage{UncachedInput: 500, Output: 80},
		},
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "auth_gateway_timeout 为 30s，重试次数为 3。",
			Usage:      provider.NormalizedUsage{UncachedInput: 200, CacheRead: 500, Output: 60},
		},
	)

	sess, err := NewSession(SessionConfig{
		SystemPrompt: "You are a docs assistant.",
		Provider:     mp,
		Registry:     reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "查一下认证超时和重试配置")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if res.StoppedByGuard {
		t.Fatalf("expected normal completion, got guard stop: %s", res.StopReason)
	}
	if res.Steps != 2 {
		t.Fatalf("Steps = %d, want 2", res.Steps)
	}
	if !strings.Contains(res.Answer, "30s") {
		t.Fatalf("unexpected answer: %q", res.Answer)
	}
	if len(mp.requests) != 2 {
		t.Fatalf("expected 2 provider calls, got %d", len(mp.requests))
	}

	// 验证两轮 Tools 声明顺序完全一致（保 Prefix Cache）
	for i := range mp.requests {
		if len(mp.requests[i].Tools) != 2 || mp.requests[i].Tools[0].Name != "rg_search" || mp.requests[i].Tools[1].Name != "read_file" {
			t.Fatalf("step %d tools order drifted: %+v", i+1, mp.requests[i].Tools)
		}
	}

	// 验证第 2 轮收到完整的 RoleTool 配对结果
	step2Msgs := mp.requests[1].Messages
	lastMsg := step2Msgs[len(step2Msgs)-1]
	if lastMsg.Role != provider.RoleTool || len(lastMsg.ToolResults) != 2 {
		t.Fatalf("expected RoleTool with 2 results, got %+v", lastMsg)
	}
	if lastMsg.ToolResults[0].CallID != "call_rg" || !strings.Contains(lastMsg.ToolResults[0].Content, "30s") {
		t.Fatalf("unexpected first tool result: %+v", lastMsg.ToolResults[0])
	}
	if lastMsg.ToolResults[1].CallID != "call_read" || !strings.Contains(lastMsg.ToolResults[1].Content, "retry: 3") {
		t.Fatalf("unexpected second tool result: %+v", lastMsg.ToolResults[1])
	}
}

func TestRunTurn_RepeatedCallLoopIntercepted(t *testing.T) {
	var execCount atomic.Int32
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "lookup",
		Description: "lookup key",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"k":{"type":"string"}}}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			execCount.Add(1)
			return "val=42", nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 连续 3 次调用完全相同的参数（第 2 次故意改键序/空白）
	mp := newMockProvider("mock", "mock-v1",
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c1", Name: "lookup", Arguments: json.RawMessage(`{"k":"x","n":1}`)}},
		},
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c2", Name: "lookup", Arguments: json.RawMessage(`{ "n" : 1 , "k" : "x" }`)}},
		},
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c3", Name: "lookup", Arguments: json.RawMessage(`{"k":"x","n":1}`)}},
		},
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "收到拦截提示，答案是 42。",
		},
	)

	sess, err := NewSession(SessionConfig{
		Provider:    mp,
		Registry:    reg,
		GuardConfig: LoopGuardConfig{MaxRepeatCalls: 2, MaxSteps: 10},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "查 x")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if got := execCount.Load(); got != 2 {
		t.Fatalf("handler executed %d times, want 2 (3rd call must be blocked)", got)
	}
	if res.Stats.BlockedCalls != 1 {
		t.Fatalf("BlockedCalls = %d, want 1", res.Stats.BlockedCalls)
	}

	// 第 4 次发给模型的请求里，最后一条必须是保留 c3 的 repeated_call_blocked 回包
	req4Msgs := mp.requests[3].Messages
	toolMsg := req4Msgs[len(req4Msgs)-1]
	if toolMsg.Role != provider.RoleTool || len(toolMsg.ToolResults) != 1 {
		t.Fatalf("expected RoleTool, got %+v", toolMsg)
	}
	if toolMsg.ToolResults[0].CallID != "c3" || !toolMsg.ToolResults[0].IsError || !strings.Contains(toolMsg.ToolResults[0].Content, "repeated_call_blocked") {
		t.Fatalf("expected repeated_call_blocked for c3, got %+v", toolMsg.ToolResults[0])
	}
}

func TestRunTurn_GuardTriggersFinishWithoutToolsWithIntactPairing(t *testing.T) {
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "echo",
		Description: "echo",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			return "ok:" + string(args), nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	// MaxSteps=2：第 1、2 步都调工具；第 2 步后触发熔断，补发第 3 次 Tools==nil 的收尾请求
	mp := newMockProvider("mock", "mock-v1",
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"step":1}`)}},
			Usage:      provider.NormalizedUsage{UncachedInput: 100, Output: 20},
		},
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c2", Name: "echo", Arguments: json.RawMessage(`{"step":2}`)}},
			Usage:      provider.NormalizedUsage{UncachedInput: 120, Output: 20},
		},
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "基于前两步结果整理出的最终总结。",
			Usage:      provider.NormalizedUsage{UncachedInput: 150, Output: 30},
		},
	)

	sess, err := NewSession(SessionConfig{
		SystemPrompt: "Base prompt",
		Provider:     mp,
		Registry:     reg,
		GuardConfig:  LoopGuardConfig{MaxSteps: 2},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "一直查下去")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if !res.StoppedByGuard {
		t.Fatalf("expected StoppedByGuard=true")
	}
	if !strings.Contains(res.StopReason, "max steps reached") {
		t.Fatalf("unexpected StopReason: %q", res.StopReason)
	}
	if res.Answer != "基于前两步结果整理出的最终总结。" {
		t.Fatalf("unexpected Answer: %q", res.Answer)
	}
	if len(mp.requests) != 3 {
		t.Fatalf("expected 3 provider calls (2 tool steps + 1 finishWithoutTools), got %d", len(mp.requests))
	}

	// 关键断言 1：收尾调用保留工具声明（防止模型把原生工具调用标记当正文吐出）但强制 tool_choice=none，
	// 且 SystemPrompt 与工具步完全一致（Prefix Cache 不失效）
	finalReq := mp.requests[2]
	if !finalReq.DisableToolUse {
		t.Fatalf("finishWithoutTools must set DisableToolUse")
	}
	if len(finalReq.Tools) != len(mp.requests[0].Tools) || len(finalReq.Tools) == 0 {
		t.Fatalf("finishWithoutTools must keep tool declarations, got %d want %d", len(finalReq.Tools), len(mp.requests[0].Tools))
	}
	if finalReq.SystemPrompt != mp.requests[0].SystemPrompt {
		t.Fatalf("finishWithoutTools must not rewrite SystemPrompt (breaks prefix cache), got %q", finalReq.SystemPrompt)
	}

	// 关键断言 2：收尾请求的最后一条消息是配对完整的 RoleTool（c2 已有结果，绝无孤儿 tool_call），
	// 熔断不向请求注入任何提示词——停止调用工具只由 DisableToolUse（tool_choice=none）保证。
	// 收尾请求末尾必须是瞬态收尾指令（仅发给本次模型调用，绝不写进 canonical history），
	// 前面紧邻已配对的 c2 RoleTool，且保留 Tools 声明以命中 Prefix Cache。
	n := len(finalReq.Messages)
	if n < 2 {
		t.Fatalf("expected at least 2 messages in final finish request, got %d", n)
	}
	lastTool := finalReq.Messages[n-2]
	if lastTool.Role != provider.RoleTool || len(lastTool.ToolResults) != 1 || lastTool.ToolResults[0].CallID != "c2" {
		t.Fatalf("expected paired RoleTool for c2 before ephemeral guard notice, got %+v", lastTool)
	}
	ephemeral := finalReq.Messages[n-1]
	if ephemeral.Role != provider.RoleUser || !strings.Contains(ephemeral.Content, "Tool execution is paused") {
		t.Fatalf("expected ephemeral guard-stop user notice at tail of finalReq, got %+v", ephemeral)
	}
	// 关键不变量：瞬态收尾指令绝不写入 sess.History()，防止污染后续轮次。
	hist := sess.History()
	for i, msg := range hist {
		if strings.Contains(msg.Content, "Tool execution is paused") || strings.Contains(msg.Content, "Tool use is now disabled") {
			t.Fatalf("guard stop notice leaked into canonical history at index %d: %+v", i, msg)
		}
	}
	if got, want := len(finalReq.Messages)-1, len(hist)-1; got != want {
		t.Fatalf("final request base messages = %d, want %d (canonical history before reply)", got, want)
	}
	for i := 0; i < len(finalReq.Messages)-1; i++ {
		if finalReq.Messages[i].Role != hist[i].Role || finalReq.Messages[i].Content != hist[i].Content {
			t.Fatalf("final request message %d = %s/%q, want canonical history %s/%q", i, finalReq.Messages[i].Role, finalReq.Messages[i].Content, hist[i].Role, hist[i].Content)
		}
	}
}

func TestSession_SwitchProviderPreservesCanonicalHistory(t *testing.T) {
	p1 := newMockProvider("openai_responses", "gpt-6.3-astra",
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "Turn 1 from GPT Responses",
			ProviderMeta: &provider.ProviderMeta{
				Provider:   "openai_responses",
				Model:      "gpt-6.3-astra",
				ResponseID: "resp_001",
			},
		},
	)
	p2 := newMockProvider("anthropic", "deepseek-flash",
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "Turn 2 from Anthropic",
			ProviderMeta: &provider.ProviderMeta{
				Provider: "anthropic",
				Model:    "deepseek-flash",
			},
		},
	)

	sess, err := NewSession(SessionConfig{Provider: p1})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sess.RunTurn(context.Background(), "第一句"); err != nil {
		t.Fatal(err)
	}
	if err := sess.SwitchProvider(p2); err != nil {
		t.Fatal(err)
	}
	res2, err := sess.RunTurn(context.Background(), "第二句")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Answer != "Turn 2 from Anthropic" {
		t.Fatalf("unexpected Turn 2 answer: %q", res2.Answer)
	}

	// p2 必须完整收到 Turn 1 的 User + Assistant（含原 ProviderMeta）+ Turn 2 的 User
	if len(p2.requests) != 1 || len(p2.requests[0].Messages) != 3 {
		t.Fatalf("expected p2 to receive 3 canonical messages, got %+v", p2.requests)
	}
	if p2.requests[0].Messages[1].ProviderMeta == nil || p2.requests[0].Messages[1].ProviderMeta.ResponseID != "resp_001" {
		t.Fatalf("expected Turn 1 ProviderMeta preserved on canonical history, got %+v", p2.requests[0].Messages[1].ProviderMeta)
	}
}

func TestSession_JSONLPersistenceCrashSafeResume(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "sessions", "demo.jsonl")

	store1, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}
	mp1 := newMockProvider("openai_chat", "deepseek-flash",
		provider.TurnResponse{Text: "答1", Usage: provider.NormalizedUsage{UncachedInput: 100, Output: 50}},
		provider.TurnResponse{Text: "答2", Usage: provider.NormalizedUsage{UncachedInput: 200, CacheRead: 100, Output: 40}},
	)
	sess1, err := NewSession(SessionConfig{
		ID:       "sess_test_resume",
		Provider: mp1,
		Store:    store1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess1.RunTurn(context.Background(), "问1"); err != nil {
		t.Fatal(err)
	}
	if _, err := sess1.RunTurn(context.Background(), "问2"); err != nil {
		t.Fatal(err)
	}
	if err := sess1.Close(); err != nil {
		t.Fatal(err)
	}

	// 模拟进程崩溃时在 JSONL 尾部留下半截损坏行
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"message","ts":"2026-12-14T19:00:00Z","message":{"role":"user"`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// 重新打开并断点续跑
	store2, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	mp2 := newMockProvider("openai_chat", "deepseek-flash")
	sess2, err := NewSession(SessionConfig{
		Provider: mp2,
		Store:    store2,
	})
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if sess2.ID() != "sess_test_resume" {
		t.Fatalf("restored ID = %q, want sess_test_resume", sess2.ID())
	}
	if got := len(sess2.History()); got != 4 {
		t.Fatalf("restored history len = %d, want 4", got)
	}
	usage := sess2.TotalUsage()
	if usage.UncachedInput != 300 || usage.CacheRead != 100 || usage.Output != 90 {
		t.Fatalf("unexpected restored usage: %+v", usage)
	}
}

func TestCompaction_SafeSplitBoundaryNeverSplitsToolPair(t *testing.T) {
	// 构造典型含工具链的历史：
	// [0] User
	// [1] Assistant(tool_calls)
	// [2] Tool(tool_results)
	// [3] Assistant(final)
	// [4] User
	// [5] Assistant(tool_calls)
	// [6] Tool(tool_results)
	// [7] Assistant(final)
	history := []provider.Message{
		provider.NewUserMessage("u1"),
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "rg_search"}}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "c1", ToolName: "rg_search", Content: "m1"}}),
		{Role: provider.RoleAssistant, Content: "a1"},
		provider.NewUserMessage("u2"),
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c2", Name: "read_file"}}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "c2", ToolName: "read_file", Content: "m2"}}),
		{Role: provider.RoleAssistant, Content: "a2"},
	}

	// keepRecent=2 时，target = 8-2 = 6（正好落在 RoleTool 上！），必须向前对齐到 [4] RoleUser
	split := findSafeSplitIndex(history, 2)
	if split != 4 {
		t.Fatalf("findSafeSplitIndex(keepRecent=2) = %d, want 4 (RoleUser boundary)", split)
	}
	if history[split].Role != provider.RoleUser {
		t.Fatalf("split index %d is role %s, want RoleUser", split, history[split].Role)
	}
}

func TestCompaction_ManualPersistAndAutoTrigger(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "compact.jsonl")
	store, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}

	mp := newMockProvider("mock", "mock-v1",
		// Turn 1
		provider.TurnResponse{Text: "答1", Usage: provider.NormalizedUsage{UncachedInput: 300, Output: 50}},
		// Turn 2
		provider.TurnResponse{Text: "答2", Usage: provider.NormalizedUsage{UncachedInput: 500, Output: 50}},
		// Turn 3 (TotalInput = 800 >= 1000 * 0.75，将触发下一次 RunTurn 前自动压缩)
		provider.TurnResponse{Text: "答3", Usage: provider.NormalizedUsage{UncachedInput: 800, Output: 50}},
		// Auto-compaction summary call (Tools == nil)
		provider.TurnResponse{Text: "- 用户完成了前两轮查询", Usage: provider.NormalizedUsage{UncachedInput: 200, Output: 40}},
		// Turn 4 (after auto-compaction)
		provider.TurnResponse{Text: "答4", Usage: provider.NormalizedUsage{UncachedInput: 250, Output: 30}},
	)

	sess, err := NewSession(SessionConfig{
		ID:       "sess_compact",
		Provider: mp,
		Store:    store,
		Compaction: CompactionConfig{
			MaxContextTokens:   1000,
			TriggerRatio:       0.75,
			KeepRecentMessages: 2,
		},
		ToolTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{"问1", "问2", "问3"} {
		if _, err := sess.RunTurn(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}

	// Turn 4 触发自动压缩
	res4, err := sess.RunTurn(context.Background(), "问4")
	if err != nil {
		t.Fatalf("Turn 4 failed: %v", err)
	}
	if !res4.Compacted {
		t.Fatalf("expected Turn 4 to trigger auto-compaction")
	}

	// 第 4 次请求（下标 3）是摘要调用，必须 Tools == nil
	if len(mp.requests[3].Tools) != 0 {
		t.Fatalf("compaction request must have nil Tools, got %d", len(mp.requests[3].Tools))
	}

	// 压缩后历史应为：[SummaryUser, SummaryAck, 问3, 答3, 问4, 答4] 共 6 条
	h := sess.History()
	if len(h) != 6 {
		t.Fatalf("compacted history len = %d, want 6: %+v", len(h), h)
	}
	if h[0].Role != provider.RoleUser || !strings.Contains(h[0].Content, "[Conversation Summary]") {
		t.Fatalf("expected summary user message at index 0, got %+v", h[0])
	}
	if h[1].Role != provider.RoleAssistant || h[1].ProviderMeta != nil {
		t.Fatalf("expected plain assistant ack with nil ProviderMeta at index 1, got %+v", h[1])
	}
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}

	// 验证 JSONL 文件里原始消息事件全部保留，且重放后恢复成完全一致的 6 条压缩后历史
	// 用 LoadAllSessionEvents 绕过 snapshot 截取，验证完整文件内容
	events, err := LoadAllSessionEvents(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var msgEvents, compactEvents, snapshotEvents int
	for _, ev := range events {
		switch ev.Type {
		case EventMessage:
			msgEvents++
		case EventCompaction:
			compactEvents++
		case EventSnapshot:
			snapshotEvents++
		}
	}
	if msgEvents != 8 || compactEvents != 1 {
		t.Fatalf("expected 8 raw message events + 1 compaction event in JSONL, got msg=%d compact=%d", msgEvents, compactEvents)
	}
	if snapshotEvents != 1 {
		t.Fatalf("expected 1 snapshot event after compaction, got %d", snapshotEvents)
	}
	_, replayedHistory, _ := ReplaySessionEvents(events)
	if len(replayedHistory) != 6 {
		t.Fatalf("replayed history len = %d, want 6", len(replayedHistory))
	}
}

func TestSession_ResetPersistsAndCrashHealsDanglingToolCalls(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "reset_and_crash.jsonl")
	store1, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}
	mp1 := newMockProvider("mock", "m1",
		provider.TurnResponse{Text: "old answer"},
		provider.TurnResponse{Text: "fresh answer"},
	)
	sess1, err := NewSession(SessionConfig{ID: "sess_reset", Provider: mp1, Store: store1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess1.RunTurn(context.Background(), "old question"); err != nil {
		t.Fatal(err)
	}
	sess1.Reset()
	if _, err := sess1.RunTurn(context.Background(), "fresh question"); err != nil {
		t.Fatal(err)
	}
	// 模拟进程在工具执行期间被 SIGKILL：末尾写入一条带 ToolCalls 的 Assistant，但没有对应 RoleTool
	if err := store1.Append(SessionEvent{
		Type: EventMessage,
		Message: &provider.Message{
			Role: provider.RoleAssistant,
			ToolCalls: []provider.ToolCall{
				{ID: "call_orphan_1", Name: "exec", Arguments: json.RawMessage(`{"command":"sleep 99"}`)},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = sess1.Close()

	// 重启重放：old question 必须被 EventReset 清除，且末尾悬挂的 call_orphan_1 必须被自动补齐 interrupted RoleTool
	events, err := LoadSessionEvents(logPath)
	if err != nil {
		t.Fatal(err)
	}
	_, history, _ := ReplaySessionEvents(events)
	if len(history) != 4 {
		t.Fatalf("expected 4 messages (fresh user, fresh asst, orphan asst, healed tool), got %d: %+v", len(history), history)
	}
	if history[0].Content != "fresh question" {
		t.Fatalf("old history resurrected after Reset: first msg = %+v", history[0])
	}
	last := history[len(history)-1]
	if last.Role != provider.RoleTool || len(last.ToolResults) != 1 || last.ToolResults[0].CallID != "call_orphan_1" || !last.ToolResults[0].IsError || !strings.Contains(last.ToolResults[0].Content, "interrupted") {
		t.Fatalf("expected crash-healed RoleTool at tail, got %+v", last)
	}
}

func TestCompaction_FormatUTF8SafeTruncation(t *testing.T) {
	// 构造超过 maxToolSnippet (1500B) 的全中文工具输出，验证截断后仍是合法 UTF-8
	bigChinese := strings.Repeat("中文日志测试", 400)
	transcript := formatHistoryForCompaction([]provider.Message{
		provider.NewToolResultsMessage([]provider.ToolResult{
			{CallID: "c1", ToolName: "exec", Content: bigChinese},
		}),
	}, nil)
	if !utf8.ValidString(transcript) {
		t.Fatalf("compaction transcript contains invalid UTF-8 after truncation")
	}
	if !strings.Contains(transcript, "...[truncated for compaction]") {
		t.Fatalf("expected truncation marker in transcript")
	}
}
