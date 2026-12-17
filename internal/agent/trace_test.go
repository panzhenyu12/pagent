package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// ── helpers ───────────────────────────────────────────────────────────────────

func newEchoRegistry(t *testing.T, risk tool.RiskLevel) *tool.Registry {
	t.Helper()
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "echo",
		Description: "echo args",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		RiskLevel:   risk,
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			return "ok:" + string(args), nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func openTraceStore(t *testing.T) (*SessionStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trace.jsonl")
	store, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

func loadAllEvents(t *testing.T, path string) []SessionEvent {
	t.Helper()
	events, err := LoadAllSessionEvents(path)
	if err != nil {
		t.Fatalf("LoadAllSessionEvents: %v", err)
	}
	return events
}

// messageEventsOf 按顺序返回所有带消息的事件。
func messageEventsOf(events []SessionEvent) []SessionEvent {
	var out []SessionEvent
	for _, ev := range events {
		if ev.Type == EventMessage && ev.Message != nil {
			out = append(out, ev)
		}
	}
	return out
}

// ── schema version + harness fingerprint ──────────────────────────────────────

func TestTrace_EveryEventCarriesSchemaVersionAndFingerprint(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m", provider.TurnResponse{Text: "答", Usage: provider.NormalizedUsage{UncachedInput: 10, Output: 2}})
	sess, err := NewSession(SessionConfig{
		Provider:           mp,
		Store:              store,
		HarnessFingerprint: "deadbeef",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	// reset 事件同样要带指纹（否则会话中途 /reset 后的事件无法归因到 Harness 版本）。
	sess.Reset()
	_ = sess.Close()

	events := loadAllEvents(t, path)
	if len(events) == 0 {
		t.Fatal("no events written")
	}
	sawReset := false
	for i, ev := range events {
		if ev.Type == EventReset {
			sawReset = true
		}
		if ev.SchemaVersion != CurrentSchemaVersion {
			t.Fatalf("event %d (%s) schema_version = %d, want %d", i, ev.Type, ev.SchemaVersion, CurrentSchemaVersion)
		}
		if ev.HarnessFingerprint != "deadbeef" {
			t.Fatalf("event %d (%s) harness_fingerprint = %q, want deadbeef", i, ev.Type, ev.HarnessFingerprint)
		}
	}
	if !sawReset {
		t.Fatal("reset event not found; the fingerprint assertion did not cover it")
	}
}

func TestTrace_SchemaVersionAndFingerprintOmittedWhenUnset(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m", provider.TurnResponse{Text: "答"})
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	for _, ev := range loadAllEvents(t, path) {
		if ev.HarnessFingerprint != "" {
			t.Fatalf("harness_fingerprint should stay empty when unset, got %q", ev.HarnessFingerprint)
		}
	}
}

// ── origin tagging ────────────────────────────────────────────────────────────

func TestTrace_UserMessageTaggedUser(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m", provider.TurnResponse{Text: "答"})
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "用户问题"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	msgs := messageEventsOf(loadAllEvents(t, path))
	if len(msgs) != 2 {
		t.Fatalf("expected user + assistant message events, got %d", len(msgs))
	}
	if msgs[0].Origin != OriginUser || msgs[0].OriginSubtype != SubtypeNone {
		t.Fatalf("user message tag = %q/%q, want user/\"\"", msgs[0].Origin, msgs[0].OriginSubtype)
	}
	// 模型输出与工具结果不加来源标签
	if msgs[1].Origin != "" {
		t.Fatalf("assistant message should be untagged, got %q", msgs[1].Origin)
	}
}

func TestTrace_ContinuationTaggedSynthetic(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "半截", StopReason: provider.StopMaxTokens},
		provider.TurnResponse{Text: "续上", StopReason: provider.StopEndTurn},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store, MaxContinuations: 2})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.RunTurn(context.Background(), "问")
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "半截续上" {
		t.Fatalf("answer = %q, want 半截续上", res.Answer)
	}
	_ = sess.Close()

	msgs := messageEventsOf(loadAllEvents(t, path))
	if len(msgs) != 4 {
		t.Fatalf("expected user/assistant/continuation/assistant, got %d", len(msgs))
	}
	cont := msgs[2]
	if cont.Message.Role != provider.RoleUser || !strings.Contains(cont.Message.Content, "cut off by the output token limit") {
		t.Fatalf("expected continuation prompt at index 2, got %+v", cont.Message)
	}
	if cont.Origin != OriginSynthetic || cont.OriginSubtype != SubtypeContinuation {
		t.Fatalf("continuation tag = %q/%q, want synthetic/continuation", cont.Origin, cont.OriginSubtype)
	}

	// 终态摘要记录续写次数
	turn := findTurn(t, loadAllEvents(t, path))
	if turn.Continuations != 1 {
		t.Fatalf("turn continuations = %d, want 1", turn.Continuations)
	}
}

func TestTrace_GuardStopInjectsNoNoticeAndNextTurnKeepsTools(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskReadOnly)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"n":1}`)}}},
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c2", Name: "echo", Arguments: json.RawMessage(`{"n":2}`)}}},
		provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "总结"},
		// 第二轮：预算与步数全新，模型必须能再次发起工具调用
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c3", Name: "echo", Arguments: json.RawMessage(`{"n":3}`)}}},
		provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "第二轮答"},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Registry: reg, Store: store, GuardConfig: LoopGuardConfig{MaxSteps: 2}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.RunTurn(context.Background(), "一直查")
	if err != nil {
		t.Fatal(err)
	}
	if !res.StoppedByGuard {
		t.Fatal("expected guard stop")
	}

	// 回归：熔断曾往 history 追加 "[SYSTEM NOTICE: ... Tool use is now disabled]"，之后每一轮模型都
	// 照做、不再调用工具。熔断必须只由代码收口（tool_choice=none + 退出循环），不得污染上下文。
	events := loadAllEvents(t, path)
	msgs := messageEventsOf(events)
	// user / asst(c1) / tool / asst(c2) / tool / asst(final)
	if len(msgs) != 6 {
		t.Fatalf("expected 6 message events, got %d", len(msgs))
	}
	for i, ev := range msgs {
		if strings.Contains(ev.Message.Content, "Tool use is now disabled") {
			t.Fatalf("guard stop must not write a notice into the session, found at message %d", i)
		}
		if ev.Origin == OriginSynthetic || ev.OriginSubtype == SubtypeGuardStop {
			t.Fatalf("message %d carries synthetic/guard_stop tag %q/%q", i, ev.Origin, ev.OriginSubtype)
		}
	}

	turn := findTurn(t, events)
	if !turn.StoppedByGuard || !strings.Contains(turn.StopReason, "max steps reached") {
		t.Fatalf("turn trace = %+v, want stopped_by_guard with max steps reason", turn)
	}
	if turn.Answer != "总结" {
		t.Fatalf("turn answer = %q, want 总结", turn.Answer)
	}

	// 收尾步的 step 记录必须标记 phase 与 DisableToolUse
	steps := stepTraces(events)
	if len(steps) != 3 {
		t.Fatalf("expected 3 step traces, got %d", len(steps))
	}
	last := steps[2]
	if last.Phase != phaseFinish || !last.DisableToolUse {
		t.Fatalf("final step = %+v, want phase=%s with disable_tool_use", last, phaseFinish)
	}
	if len(last.Tools) != 1 || last.Tools[0] != "echo" {
		t.Fatalf("final step tools = %v, want [echo] (declarations kept)", last.Tools)
	}

	// 下一轮：历史里没有那条通知，工具能力必须恢复。
	res2, err := sess.RunTurn(context.Background(), "再查一次")
	if err != nil {
		t.Fatal(err)
	}
	if res2.StoppedByGuard {
		t.Fatal("second turn must not be stopped by guard")
	}
	if res2.Answer != "第二轮答" {
		t.Fatalf("second turn answer = %q, want 第二轮答", res2.Answer)
	}
	_ = sess.Close()

	all := loadAllEvents(t, path)
	for i, ev := range messageEventsOf(all) {
		if strings.Contains(ev.Message.Content, "Tool use is now disabled") {
			t.Fatalf("notice leaked into message event %d", i)
		}
	}
	// 第二轮确实执行了工具：c3 的结果在 history 里
	var sawC3 bool
	for _, ev := range messageEventsOf(all) {
		if ev.Message.Role == provider.RoleTool {
			for _, tr := range ev.Message.ToolResults {
				if tr.CallID == "c3" && !tr.IsError {
					sawC3 = true
				}
			}
		}
	}
	if !sawC3 {
		t.Fatal("second turn did not execute tool call c3; tools were still disabled after guard stop")
	}
}

func TestTrace_CompactionTaggedCompaction(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答1"},
		provider.TurnResponse{Text: "答2"},
		provider.TurnResponse{Text: "答3"},
		provider.TurnResponse{Text: "- 摘要"}, // Compact 的摘要调用
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store, Compaction: CompactionConfig{KeepRecentMessages: 2}})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"问1", "问2", "问3"} {
		if _, err := sess.RunTurn(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sess.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	events := loadAllEvents(t, path)
	var compactionEv *SessionEvent
	var snapshotEv *SessionEvent
	for i := range events {
		switch events[i].Type {
		case EventCompaction:
			compactionEv = &events[i]
		case EventSnapshot:
			snapshotEv = &events[i]
		}
	}
	if compactionEv == nil || snapshotEv == nil {
		t.Fatal("expected both compaction and snapshot events")
	}
	if compactionEv.Origin != OriginCompaction || compactionEv.OriginSubtype != SubtypeCompaction {
		t.Fatalf("compaction tag = %q/%q, want compaction/compaction", compactionEv.Origin, compactionEv.OriginSubtype)
	}
	if len(snapshotEv.SnapshotOrigins) != len(snapshotEv.Snapshot) {
		t.Fatalf("snapshot_origins len = %d, snapshot len = %d", len(snapshotEv.SnapshotOrigins), len(snapshotEv.Snapshot))
	}
	if snapshotEv.SnapshotOrigins[0] != OriginCompaction || snapshotEv.SnapshotOrigins[1] != OriginCompaction {
		t.Fatalf("summary pair should be tagged compaction, got %v", snapshotEv.SnapshotOrigins[:2])
	}
	for i := 2; i < len(snapshotEv.SnapshotOrigins); i++ {
		if snapshotEv.SnapshotOrigins[i] != "" {
			t.Fatalf("tail message %d should be untagged, got %q", i, snapshotEv.SnapshotOrigins[i])
		}
	}
}

// ── step traces ───────────────────────────────────────────────────────────────

func TestTrace_StepRecordsRequestParamsAndUsage(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskReadOnly)
	mp := newMockProvider("mock", "mock-v1",
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"n":1}`)}},
			Usage:      provider.NormalizedUsage{UncachedInput: 100, Output: 20},
		},
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       "完成",
			Usage:      provider.NormalizedUsage{UncachedInput: 200, CacheRead: 50, Output: 30},
		},
	)
	sess, err := NewSession(SessionConfig{
		Provider:        mp,
		Registry:        reg,
		Store:           store,
		MaxOutputTokens: 4096,
		ThinkingLevel:   provider.ThinkingMedium,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	steps := stepTraces(loadAllEvents(t, path))
	if len(steps) != 2 {
		t.Fatalf("expected 2 step traces, got %d", len(steps))
	}
	first := steps[0]
	if first.Step != 1 || first.Phase != phaseLoop || first.Provider != "mock" || first.Model != "mock-v1" {
		t.Fatalf("step 1 header = %+v", first)
	}
	if first.MaxTokens != 4096 || first.Thinking != string(provider.ThinkingMedium) {
		t.Fatalf("step 1 request params = %+v", first)
	}
	if len(first.Tools) != 1 || first.Tools[0] != "echo" {
		t.Fatalf("step 1 tools = %v, want [echo]", first.Tools)
	}
	if first.HistoryLen != 1 {
		t.Fatalf("step 1 history_len = %d, want 1 (user only)", first.HistoryLen)
	}
	if first.StopReason != string(provider.StopToolUse) {
		t.Fatalf("step 1 stop_reason = %q", first.StopReason)
	}
	if first.Usage.UncachedInput != 100 || first.Usage.Output != 20 {
		t.Fatalf("step 1 usage = %+v", first.Usage)
	}
	if first.WeightedUnits != 100*1.0+20*4.0 {
		t.Fatalf("step 1 weighted_units = %v, want 180", first.WeightedUnits)
	}
	if second := steps[1]; second.HistoryLen != 3 || second.Usage.CacheRead != 50 {
		t.Fatalf("step 2 = %+v, want history_len 3 and cache_read 50", second)
	}
}

// 显式 0.0 既是发往 Provider 的请求参数，也必须原样落盘到 EventStep（omitempty 不能吞掉指针指向的零值）。
func TestTrace_StepTemperatureZeroPassedAndPersisted(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m", provider.TurnResponse{Text: "答"})
	temperature := 0.0
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store, Temperature: &temperature})
	if err != nil {
		t.Fatal(err)
	}
	// NewSession 必须拷贝指针值：调用方之后再改原变量也不能影响会话内请求
	temperature = 0.9
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	if len(mp.requests) != 1 {
		t.Fatalf("expected 1 provider request, got %d", len(mp.requests))
	}
	if got := mp.requests[0].Temperature; got == nil {
		t.Fatal("provider request temperature = nil, want explicit 0")
	} else if *got != 0 {
		t.Fatalf("provider request temperature = %v, want 0", *got)
	}

	steps := stepTraces(loadAllEvents(t, path))
	if len(steps) != 1 {
		t.Fatalf("expected 1 step trace, got %d", len(steps))
	}
	if got := steps[0].Temperature; got == nil {
		t.Fatal("step trace temperature = nil, want explicit 0")
	} else if *got != 0 {
		t.Fatalf("step trace temperature = %v, want 0", *got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"temperature":0`) {
		t.Fatalf("step event JSONL must record explicit temperature 0, got: %s", raw)
	}
}

func TestTrace_StepTemperatureOmittedWhenUnset(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m", provider.TurnResponse{Text: "答"})
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	if len(mp.requests) != 1 {
		t.Fatalf("expected 1 provider request, got %d", len(mp.requests))
	}
	if got := mp.requests[0].Temperature; got != nil {
		t.Fatalf("provider request temperature = %v, want nil", *got)
	}
	steps := stepTraces(loadAllEvents(t, path))
	if len(steps) != 1 {
		t.Fatalf("expected 1 step trace, got %d", len(steps))
	}
	if steps[0].Temperature != nil {
		t.Fatalf("step trace temperature = %v, want nil", *steps[0].Temperature)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"temperature"`) {
		t.Fatalf("step event JSONL must omit temperature when unset, got: %s", raw)
	}
}

func TestTrace_UsageCountedOnceOnReplay(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答1", Usage: provider.NormalizedUsage{UncachedInput: 100, Output: 10}},
		provider.TurnResponse{Text: "答2", Usage: provider.NormalizedUsage{UncachedInput: 200, CacheRead: 50, Output: 20}},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"问1", "问2"} {
		if _, err := sess.RunTurn(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	runtime := sess.TotalUsage()
	_ = sess.Close()

	events, err := LoadSessionEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	_, _, replayed := ReplaySessionEvents(events)
	if replayed != runtime {
		t.Fatalf("replayed usage %+v != runtime usage %+v (double counting?)", replayed, runtime)
	}
	// 逐步账单之和必须等于累计账单
	var sum provider.NormalizedUsage
	for _, st := range stepTraces(loadAllEvents(t, path)) {
		sum = sum.Add(st.Usage)
	}
	if sum != runtime {
		t.Fatalf("step usage sum %+v != runtime %+v", sum, runtime)
	}
}

// ── tool result outcomes ──────────────────────────────────────────────────────

func TestTrace_ToolResultOutcome_ExecutedAndBlocked(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskReadOnly)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"k":"x"}`)}}},
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c2", Name: "echo", Arguments: json.RawMessage(`{"k":"x"}`)}}},
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c3", Name: "echo", Arguments: json.RawMessage(`{"k":"x"}`)}}},
		provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "完成"},
	)
	sess, err := NewSession(SessionConfig{
		Provider:    mp,
		Registry:    reg,
		Store:       store,
		GuardConfig: LoopGuardConfig{MaxRepeatCalls: 2, MaxSteps: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	byCall := toolOutcomesByCall(t, loadAllEvents(t, path))
	if got := byCall["c1"]; got.Outcome != ToolResultExecuted {
		t.Fatalf("c1 outcome = %q, want executed", got.Outcome)
	}
	if got := byCall["c2"]; got.Outcome != ToolResultExecuted {
		t.Fatalf("c2 outcome = %q, want executed", got.Outcome)
	}
	if got := byCall["c3"]; got.Outcome != ToolResultBlocked {
		t.Fatalf("c3 outcome = %q, want guard_blocked", got.Outcome)
	}
}

func TestTrace_ToolResultOutcome_UserDeniedWithReason(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskSideEffect)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"k":"x"}`)}}},
		provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "已停止"},
	)
	sess, err := NewSession(SessionConfig{
		Provider:     mp,
		Registry:     reg,
		Store:        store,
		ApprovalMode: ModeAsk,
		Approver: ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
			return ApprovalResponse{Decision: ApprovalDeny, Reason: "先别动这个文件"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	byCall := toolOutcomesByCall(t, loadAllEvents(t, path))
	got := byCall["c1"]
	if got.Outcome != ToolResultDeniedUser {
		t.Fatalf("c1 outcome = %q, want user_denied", got.Outcome)
	}
	if got.Reason != "先别动这个文件" {
		t.Fatalf("c1 reason = %q, want the human correction", got.Reason)
	}
}

func TestTrace_ToolResultOutcome_ReadOnlyModeDenied(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskSideEffect)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"k":"x"}`)}}},
		provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "已停止"},
	)
	sess, err := NewSession(SessionConfig{
		Provider:     mp,
		Registry:     reg,
		Store:        store,
		ApprovalMode: ModeReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	if got := toolOutcomesByCall(t, loadAllEvents(t, path))["c1"]; got.Outcome != ToolResultDeniedReadOnly {
		t.Fatalf("c1 outcome = %q, want readonly_denied", got.Outcome)
	}
}

func TestTrace_ToolResultOutcome_AIDenied(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskSideEffect)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"k":"x"}`)}}},
		provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "已停止"},
	)
	sess, err := NewSession(SessionConfig{
		Provider:     mp,
		Registry:     reg,
		Store:        store,
		ApprovalMode: ModeAuto,
		AutoReviewer: AutoReviewerFunc(func(ctx context.Context, userGoal string, req ApprovalRequest) (ReviewResult, error) {
			return ReviewResult{Verdict: ReviewDeny, Reason: "looks destructive"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	got := toolOutcomesByCall(t, loadAllEvents(t, path))["c1"]
	if got.Outcome != ToolResultDeniedAI {
		t.Fatalf("c1 outcome = %q, want ai_denied", got.Outcome)
	}
	if got.Reason != "looks destructive" {
		t.Fatalf("c1 reason = %q", got.Reason)
	}
}

// ── turn traces ───────────────────────────────────────────────────────────────

func TestTrace_TurnSummaryOnSuccess(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答案", Usage: provider.NormalizedUsage{Output: 5}},
		provider.TurnResponse{Text: "答案", Usage: provider.NormalizedUsage{Output: 5}},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "再问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	events := loadAllEvents(t, path)
	var turns []TurnTrace
	for _, ev := range events {
		if ev.Type == EventTurn && ev.Turn != nil {
			turns = append(turns, *ev.Turn)
		}
	}
	if len(turns) != 2 {
		t.Fatalf("expected 2 turn events, got %d", len(turns))
	}
	if turns[0].Seq != 1 || turns[1].Seq != 2 {
		t.Fatalf("turn seq = %d,%d want 1,2", turns[0].Seq, turns[1].Seq)
	}
	for i, tt := range turns {
		if tt.Answer != "答案" || tt.Steps != 1 || tt.StoppedByGuard || tt.Error != "" {
			t.Fatalf("turn %d = %+v", i, tt)
		}
	}
}

func TestTrace_TurnSummaryOnProviderError(t *testing.T) {
	store, path := openTraceStore(t)
	// 脚本耗尽 -> mockProvider 返回错误
	mp := newMockProvider("mock", "m")
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err == nil {
		t.Fatal("expected provider error")
	}
	_ = sess.Close()

	tt := findTurn(t, loadAllEvents(t, path))
	if tt.Error == "" {
		t.Fatal("failed turn must record its error")
	}
	if !strings.Contains(tt.Error, "provider mock failed") {
		t.Fatalf("turn error = %q", tt.Error)
	}
}

// 回归：失败路径的步数必须取自 LoopGuard（result.Steps 在中途失败时恒为 0），
// 且与成功/熔断路径一样记录续写次数，否则同一份 Trace 里步数口径不一致。
func TestTrace_FailedTurnRecordsGuardStepsAndContinuations(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskReadOnly)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"n":1}`)}}},
		provider.TurnResponse{StopReason: provider.StopMaxTokens, Text: "半截"},
		// 第 3 步脚本耗尽 -> provider 报错
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Registry: reg, Store: store, MaxContinuations: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err == nil {
		t.Fatal("expected provider error at step 3")
	}
	_ = sess.Close()

	tt := findTurn(t, loadAllEvents(t, path))
	if tt.Steps != 2 {
		t.Fatalf("failed turn steps = %d, want 2 (two completed model calls)", tt.Steps)
	}
	if tt.Continuations != 1 {
		t.Fatalf("failed turn continuations = %d, want 1", tt.Continuations)
	}
	if !strings.Contains(tt.Error, "failed at step 3") {
		t.Fatalf("turn error = %q, want step 3", tt.Error)
	}
}

func TestTrace_ApprovalInterruptedRecordsGuardStepsAndContinuations(t *testing.T) {
	store, path := openTraceStore(t)
	reg := newEchoRegistry(t, tool.RiskSideEffect)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopMaxTokens, Text: "半截"},
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"n":1}`)}}},
	)
	sess, err := NewSession(SessionConfig{
		Provider:         mp,
		Registry:         reg,
		Store:            store,
		MaxContinuations: 2,
		ApprovalMode:     ModeAsk,
		Approver: ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error) {
			return ApprovalResponse{}, errors.New("user canceled")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err == nil {
		t.Fatal("expected approval interruption")
	}
	_ = sess.Close()

	tt := findTurn(t, loadAllEvents(t, path))
	if tt.Steps != 2 {
		t.Fatalf("interrupted turn steps = %d, want 2", tt.Steps)
	}
	if tt.Continuations != 1 {
		t.Fatalf("interrupted turn continuations = %d, want 1", tt.Continuations)
	}
	if !strings.Contains(tt.Error, "approval interrupted at step 2") {
		t.Fatalf("turn error = %q", tt.Error)
	}
	// 被取消的调用仍要补齐配对结果
	if got := toolOutcomesByCall(t, loadAllEvents(t, path))["c1"]; got.Outcome != ToolResultCanceled {
		t.Fatalf("c1 outcome = %q, want canceled", got.Outcome)
	}
}

// 回归：断点续跑后 turn.seq 必须接着文件里已有的最大值递增，Reset 也不清零。
func TestTrace_TurnSeqContinuesAcrossResumeAndReset(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答1"},
		provider.TurnResponse{Text: "答2"},
		provider.TurnResponse{Text: "答3"},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问1"); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问2"); err != nil {
		t.Fatal(err)
	}
	sess.Reset()
	if _, err := sess.RunTurn(context.Background(), "问3"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	// 同一份 JSONL 重新打开续跑
	store2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	sess2, err := NewSession(SessionConfig{Provider: newMockProvider("mock", "m", provider.TurnResponse{Text: "答4"}), Store: store2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess2.RunTurn(context.Background(), "问4"); err != nil {
		t.Fatal(err)
	}
	_ = sess2.Close()

	assertTurnSeqs(t, loadAllEvents(t, path), 1, 2, 3, 4)
}

// 回归：序号必须跨 snapshot 统计。压缩后 LoadSessionEvents 只返回 snapshot 起的事件，
// 若只用截取后的事件恢复序号，续跑第一轮会重新从 1 开始，与 snapshot 之前的序号冲突。
func TestTrace_TurnSeqContinuesAcrossSnapshot(t *testing.T) {
	store, path := openTraceStore(t)
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答1"},
		provider.TurnResponse{Text: "答2"},
		provider.TurnResponse{Text: "答3"},
		provider.TurnResponse{Text: "- 摘要"}, // Compact 的摘要调用
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store, Compaction: CompactionConfig{KeepRecentMessages: 2}})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"问1", "问2", "问3"} {
		if _, err := sess.RunTurn(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sess.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	// snapshot 之后没有任何 turn 事件：截取后的回放集里序号最大值为 0
	trimmed, err := LoadSessionEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := maxTurnSeq(trimmed); got != 0 {
		t.Fatalf("precondition: truncated events should carry no turn seq, got %d", got)
	}

	store2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	sess2, err := NewSession(SessionConfig{Provider: newMockProvider("mock", "m", provider.TurnResponse{Text: "答4"}), Store: store2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess2.RunTurn(context.Background(), "问4"); err != nil {
		t.Fatal(err)
	}
	_ = sess2.Close()

	assertTurnSeqs(t, loadAllEvents(t, path), 1, 2, 3, 4)
}

// ── wire safety + backward compatibility ──────────────────────────────────────

func TestTrace_TagsNeverEnterProviderMessage(t *testing.T) {
	store, _ := openTraceStore(t)
	mp := newMockProvider("mock", "m", provider.TurnResponse{Text: "答"})
	sess, err := NewSession(SessionConfig{Provider: mp, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RunTurn(context.Background(), "问"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	// 请求里的 Message 不含任何旁路字段
	for _, req := range mp.requests {
		for _, m := range req.Messages {
			b, _ := json.Marshal(m)
			for _, forbidden := range []string{"origin", "outcome", "harness_fingerprint", "tool_results"} {
				if strings.Contains(string(b), forbidden) {
					t.Fatalf("provider message leaked trace field %q: %s", forbidden, b)
				}
			}
		}
	}
}

func TestTrace_LegacyEventsStillReplay(t *testing.T) {
	// 手写 v0 事件（无 schema_version / origin / step / turn）必须原样回放
	events := []SessionEvent{
		{Type: EventMeta, SessionID: "sess_legacy"},
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleUser, Content: "问"}},
		{Type: EventUsage, Usage: &provider.NormalizedUsage{UncachedInput: 7, Output: 3}},
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleAssistant, Content: "答"}},
	}
	id, history, usage := ReplaySessionEvents(events)
	if id != "sess_legacy" {
		t.Fatalf("session id = %q", id)
	}
	if len(history) != 2 || history[0].Content != "问" || history[1].Content != "答" {
		t.Fatalf("legacy history = %+v", history)
	}
	if usage.UncachedInput != 7 || usage.Output != 3 {
		t.Fatalf("legacy usage = %+v", usage)
	}
}

func TestTrace_LegacyGuardStopNoticeDroppedOnReplay(t *testing.T) {
	// 旧版本把熔断通知当普通消息写进了 history。续跑这类会话时必须按 origin 标签摘掉它，
	// 否则之后的每一轮模型都会认为工具已被禁用。
	events := []SessionEvent{
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleUser, Content: "问"}, Origin: OriginUser},
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleAssistant, Content: "查过了"}},
		{
			Type:          EventMessage,
			Message:       &provider.Message{Role: provider.RoleUser, Content: "[SYSTEM NOTICE: max steps reached (2/2). Tool use is now disabled. ...]"},
			Origin:        OriginSynthetic,
			OriginSubtype: SubtypeGuardStop,
		},
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleAssistant, Content: "总结"}},
	}
	_, history, _ := ReplaySessionEvents(events)
	if len(history) != 3 {
		t.Fatalf("replayed history = %d messages, want 3 (notice dropped): %+v", len(history), history)
	}
	for i, msg := range history {
		if strings.Contains(msg.Content, "Tool use is now disabled") {
			t.Fatalf("legacy guard notice survived replay at %d", i)
		}
	}
	if history[2].Role != provider.RoleAssistant || history[2].Content != "总结" {
		t.Fatalf("history tail = %+v, want the final assistant answer", history[2])
	}
}

func TestTrace_SnapshotWithoutOriginsStillReplays(t *testing.T) {
	events := []SessionEvent{
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleUser, Content: "旧"}},
		{Type: EventSnapshot, Snapshot: []provider.Message{
			{Role: provider.RoleUser, Content: "[Conversation Summary]\n摘要"},
			{Role: provider.RoleAssistant, Content: compactionAckText},
		}},
	}
	_, history, _ := ReplaySessionEvents(events)
	if len(history) != 2 || history[0].Content != "[Conversation Summary]\n摘要" {
		t.Fatalf("snapshot without origins should replay as-is, got %+v", history)
	}
}

// ── extractors ────────────────────────────────────────────────────────────────

func findTurn(t *testing.T, events []SessionEvent) TurnTrace {
	t.Helper()
	for _, ev := range events {
		if ev.Type == EventTurn && ev.Turn != nil {
			return *ev.Turn
		}
	}
	t.Fatal("no turn event found")
	return TurnTrace{}
}

// assertTurnSeqs 按落盘顺序断言 turn 序号严格等于 want（序号必须全局单调、无重复）。
func assertTurnSeqs(t *testing.T, events []SessionEvent, want ...uint64) {
	t.Helper()
	var got []uint64
	for _, ev := range events {
		if ev.Type == EventTurn && ev.Turn != nil {
			got = append(got, ev.Turn.Seq)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("turn seqs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("turn seqs = %v, want %v", got, want)
		}
	}
}

func stepTraces(events []SessionEvent) []StepTrace {
	var out []StepTrace
	for _, ev := range events {
		if ev.Type == EventStep && ev.Step != nil {
			out = append(out, *ev.Step)
		}
	}
	return out
}

func toolOutcomesByCall(t *testing.T, events []SessionEvent) map[string]TraceToolResult {
	t.Helper()
	out := map[string]TraceToolResult{}
	for _, ev := range events {
		if ev.Type != EventMessage {
			continue
		}
		for _, tr := range ev.ToolResults {
			out[tr.CallID] = tr
		}
	}
	return out
}
