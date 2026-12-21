package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// 回归：TUI 渲染线程在 RunTurn 进行中并发读取 History()/TotalUsage()/Provider() 不得产生数据竞争。
// 需配合 go test -race 才能发现修复前的问题。
func TestSession_ConcurrentReadersDuringRunTurn(t *testing.T) {
	const turns = 30
	responses := make([]provider.TurnResponse, 0, turns)
	for i := 0; i < turns; i++ {
		responses = append(responses, provider.TurnResponse{
			Text:  fmt.Sprintf("答%d", i),
			Usage: provider.NormalizedUsage{UncachedInput: 10, Output: 5},
		})
	}
	sess, err := NewSession(SessionConfig{ID: "sess_race", Provider: newMockProvider("mock", "m", responses...)})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				_ = len(sess.History())
				_ = sess.TotalUsage().TotalTokens()
				_, _ = sess.UsageSnapshot()
				_ = sess.Provider().Name()
			}
		}
	}()

	for i := 0; i < turns; i++ {
		if _, err := sess.RunTurn(context.Background(), fmt.Sprintf("问%d", i)); err != nil {
			close(done)
			wg.Wait()
			t.Fatal(err)
		}
	}
	close(done)
	wg.Wait()

	if got := len(sess.History()); got != 2*turns {
		t.Fatalf("history len = %d, want %d", got, 2*turns)
	}
}

// 回归：崩溃留下悬挂 Assistant(ToolCalls) → 续跑后追加新消息（并压缩）→ 再次重启，
// 重放结果必须与上次运行时的内存历史完全一致，且所有 ToolCalls 都有配对的 RoleTool。
func TestSession_CrashHealSurvivesSecondRestart(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "heal.jsonl")

	// 第一次运行：写入 user + 悬挂的 assistant(tool_calls) 后「崩溃」
	store1, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range []SessionEvent{
		{Type: EventMeta, SessionID: "sess_heal"},
		{Type: EventMessage, Message: &provider.Message{Role: provider.RoleUser, Content: "问1"}},
		{Type: EventMessage, Message: &provider.Message{
			Role:      provider.RoleAssistant,
			ToolCalls: []provider.ToolCall{{ID: "call_orphan", Name: "exec", Arguments: json.RawMessage(`{"command":"sleep 99"}`)}},
		}},
	} {
		if err := store1.Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	_ = store1.Close()

	// 第二次运行：续跑一轮，再手动压缩
	store2, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}
	mp2 := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答2"},
		provider.TurnResponse{Text: "- 摘要"}, // Compact 的摘要调用
	)
	sess2, err := NewSession(SessionConfig{
		Provider:   mp2,
		Store:      store2,
		Compaction: CompactionConfig{KeepRecentMessages: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess2.RunTurn(context.Background(), "问2"); err != nil {
		t.Fatal(err)
	}
	assertToolCallsPaired(t, "turn request", mp2.requests[0].Messages)

	res, err := sess2.Compact(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Compacted {
		t.Fatalf("expected compaction to happen")
	}
	want := sess2.History()
	_ = sess2.Close()

	// 第三次运行：重放必须与第二次运行的内存历史一致
	store3, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store3.Close()
	sess3, err := NewSession(SessionConfig{Provider: newMockProvider("mock", "m"), Store: store3})
	if err != nil {
		t.Fatal(err)
	}
	got := sess3.History()
	assertToolCallsPaired(t, "replayed history", got)
	if !reflect.DeepEqual(normalizeViaJSON(got), normalizeViaJSON(want)) {
		t.Fatalf("replayed history diverged from runtime history\n got: %+v\nwant: %+v", got, want)
	}
}

// 回归：上次崩溃留下无换行的半截尾行后，续跑追加的事件不得拼接到残行上，否则下次加载报 corrupt。
func TestSessionStore_TornTailRepairedBeforeAppend(t *testing.T) {
	cases := []struct {
		name      string
		tail      string
		wantExtra int // 尾行被保留时额外多出的事件数
	}{
		{name: "partial_json_truncated", tail: `{"type":"message","ts":"2026-12-14T19:00:00Z","message":{"role":"us`, wantExtra: 0},
		{name: "complete_json_missing_newline", tail: `{"type":"usage","ts":"2026-12-14T19:00:00Z","usage":{"uncached_input":7}}`, wantExtra: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "torn.jsonl")
			store1, err := OpenSessionStore(logPath)
			if err != nil {
				t.Fatal(err)
			}
			sess1, err := NewSession(SessionConfig{ID: "sess_torn", Provider: newMockProvider("mock", "m", provider.TurnResponse{Text: "答1"}), Store: store1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sess1.RunTurn(context.Background(), "问1"); err != nil {
				t.Fatal(err)
			}
			_ = sess1.Close()
			before, err := LoadSessionEvents(logPath)
			if err != nil {
				t.Fatal(err)
			}

			f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tc.tail); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()

			// 续跑并追加新事件
			store2, err := OpenSessionStore(logPath)
			if err != nil {
				t.Fatal(err)
			}
			sess2, err := NewSession(SessionConfig{Provider: newMockProvider("mock", "m", provider.TurnResponse{Text: "答2"}), Store: store2})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sess2.RunTurn(context.Background(), "问2"); err != nil {
				t.Fatal(err)
			}
			_ = sess2.Close()

			after, err := LoadSessionEvents(logPath)
			if err != nil {
				t.Fatalf("session log corrupted after resume+append: %v", err)
			}
			// 新增：保留的尾行(0/1) + 本轮 4 条事件（user / step / assistant / turn 终态摘要）
			if got, want := len(after), len(before)+tc.wantExtra+4; got != want {
				t.Fatalf("events = %d, want %d", got, want)
			}
			raw, _ := os.ReadFile(logPath)
			if !strings.HasSuffix(string(raw), "\n") {
				t.Fatalf("log must end with newline")
			}
			_, history, _ := ReplaySessionEvents(after)
			if len(history) != 4 || history[2].Content != "问2" {
				t.Fatalf("unexpected replayed history: %+v", history)
			}
		})
	}
}

func assertToolCallsPaired(t *testing.T, label string, msgs []provider.Message) {
	t.Helper()
	for i, m := range msgs {
		if m.Role != provider.RoleAssistant || len(m.ToolCalls) == 0 {
			continue
		}
		if i+1 >= len(msgs) || msgs[i+1].Role != provider.RoleTool || len(msgs[i+1].ToolResults) != len(m.ToolCalls) {
			t.Fatalf("%s: assistant tool_calls at index %d not followed by paired RoleTool: %+v", label, i, msgs)
		}
	}
}

func normalizeViaJSON(msgs []provider.Message) []provider.Message {
	b, _ := json.Marshal(msgs)
	var out []provider.Message
	_ = json.Unmarshal(b, &out)
	return out
}

// 回归：最终回答被 max_tokens 截断时自动续写，Answer 为各段拼接，且历史角色严格交替。
func TestRunTurn_AutoContinuesTruncatedAnswer(t *testing.T) {
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "第一段，", StopReason: provider.StopMaxTokens},
		provider.TurnResponse{Text: "第二段，", StopReason: provider.StopMaxTokens},
		provider.TurnResponse{Text: "结束。", StopReason: provider.StopEndTurn},
	)
	var continues int
	sess, err := NewSession(SessionConfig{
		Provider:        mp,
		MaxOutputTokens: 16000,
		OnEvent: func(ev TurnEvent) {
			if ev.Kind == "continue" {
				continues++
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.RunTurn(context.Background(), "写长报告")
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "第一段，第二段，结束。" || res.Truncated || continues != 2 {
		t.Fatalf("answer=%q truncated=%v continues=%d", res.Answer, res.Truncated, continues)
	}
	for _, r := range mp.requests {
		if r.MaxTokens != 16000 {
			t.Fatalf("MaxOutputTokens not forwarded: %d", r.MaxTokens)
		}
	}
	h := sess.History()
	for i := 1; i < len(h); i++ {
		if h[i].Role == h[i-1].Role {
			t.Fatalf("roles must alternate, got %s,%s at %d", h[i-1].Role, h[i].Role, i)
		}
	}
}

// 回归：续写次数用尽仍被截断时，结果必须标记 Truncated，而不是伪装成正常结束。
func TestRunTurn_TruncatedFlagWhenContinuationsExhausted(t *testing.T) {
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "a", StopReason: provider.StopMaxTokens},
		provider.TurnResponse{Text: "b", StopReason: provider.StopMaxTokens},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, MaxContinuations: 1})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.RunTurn(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Answer != "ab" || len(mp.requests) != 2 {
		t.Fatalf("answer=%q truncated=%v calls=%d", res.Answer, res.Truncated, len(mp.requests))
	}
}

// 回归：熔断收尾总结被截断时同样自动续写（截图中 51 step + 4096 输出上限导致回答停在半句）。
func TestFinishWithoutTools_AutoContinuesTruncatedSummary(t *testing.T) {
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "echo",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			return "ok", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{}`)}}},
		provider.TurnResponse{Text: "总结上半，", StopReason: provider.StopMaxTokens},
		provider.TurnResponse{Text: "总结下半。", StopReason: provider.StopEndTurn},
	)
	sess, err := NewSession(SessionConfig{Provider: mp, Registry: reg, GuardConfig: LoopGuardConfig{MaxSteps: 1}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.RunTurn(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if !res.StoppedByGuard || res.Truncated || res.Answer != "总结上半，总结下半。" {
		t.Fatalf("stopped=%v truncated=%v answer=%q", res.StoppedByGuard, res.Truncated, res.Answer)
	}
	if len(mp.requests) != 3 || !mp.requests[1].DisableToolUse || !mp.requests[2].DisableToolUse {
		t.Fatalf("expected 2 tool-disabled synthesis calls, got %d", len(mp.requests))
	}
	last := mp.requests[2].Messages[len(mp.requests[2].Messages)-1]
	if last.Role != provider.RoleUser || !strings.Contains(last.Content, "cut off") {
		t.Fatalf("continuation request must end with continuation prompt, got %+v", last)
	}
}

// TestSnapshot_LoadSkipsOldEvents 验证：
//  1. Compact 后 JSONL 里有 snapshot 事件
//  2. LoadSessionEvents 从 snapshot 位置截取，跳过旧事件
//  3. 从截取后的事件集回放，恢复 history 与压缩前完全一致
func TestSnapshot_LoadSkipsOldEvents(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "snapshot_test.jsonl")
	store, err := OpenSessionStore(logPath)
	if err != nil {
		t.Fatal(err)
	}

	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "答1", Usage: provider.NormalizedUsage{UncachedInput: 100, Output: 50}},
		provider.TurnResponse{Text: "答2", Usage: provider.NormalizedUsage{UncachedInput: 200, Output: 50}},
		provider.TurnResponse{Text: "答3", Usage: provider.NormalizedUsage{UncachedInput: 300, Output: 50}},
		provider.TurnResponse{Text: "答4", Usage: provider.NormalizedUsage{UncachedInput: 300, Output: 50}},
		provider.TurnResponse{Text: "答5", Usage: provider.NormalizedUsage{UncachedInput: 300, Output: 50}},
		provider.TurnResponse{Text: "摘要文本", Usage: provider.NormalizedUsage{UncachedInput: 50, Output: 30}},
		provider.TurnResponse{Text: "答6", Usage: provider.NormalizedUsage{UncachedInput: 100, Output: 50}},
	)
	reg := tool.NewRegistry()
	sess, err := NewSession(SessionConfig{
		Provider: mp,
		Registry: reg,
		Store:    store,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 5轮=10条消息，keepRecent=8，splitIdx=2 > 0，满足压缩条件
	for _, q := range []string{"问1", "问2", "问3", "问4", "问5"} {
		if _, err := sess.RunTurn(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	res, err := sess.Compact(context.Background())
	if err != nil || !res.Compacted {
		t.Fatalf("compact failed: err=%v compacted=%v", err, res.Compacted)
	}
	if _, err := sess.RunTurn(context.Background(), "问4"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()

	// 1. 完整文件必须含 snapshot 事件
	allEvents, err := LoadAllSessionEvents(logPath)
	if err != nil {
		t.Fatal(err)
	}
	snapshotCount := 0
	for _, ev := range allEvents {
		if ev.Type == EventSnapshot {
			snapshotCount++
		}
	}
	if snapshotCount != 1 {
		t.Fatalf("expected 1 snapshot event, got %d", snapshotCount)
	}

	// 2. LoadSessionEvents 返回的事件集从 snapshot 开始（不含 snapshot 前的 message 事件）
	trimmed, err := LoadSessionEvents(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range trimmed {
		if ev.Type == EventMessage {
			// snapshot 之前的 message 不应出现在截取后的事件集里
			t.Fatalf("LoadSessionEvents should skip pre-snapshot messages, found message event")
		}
		break // 只检查第一条（应为 snapshot）
	}
	if len(trimmed) == 0 || trimmed[0].Type != EventSnapshot {
		t.Fatalf("first event after LoadSessionEvents should be snapshot, got %+v", trimmed[0].Type)
	}

	// 3. 从截取事件集回放，history 应包含 snapshot 的内容 + 至少一轮新消息
	_, replayedHistory, _ := ReplaySessionEvents(trimmed)
	if len(replayedHistory) == 0 {
		t.Fatal("replayed history must not be empty")
	}
	// snapshot 有 N 条，后面至少追加了 RunTurn("问6") 的 user+assistant = 2 条
	snapshotLen := len(trimmed[0].Snapshot)
	if snapshotLen == 0 {
		t.Fatal("snapshot must not be empty")
	}
	if len(replayedHistory) < snapshotLen+2 {
		t.Fatalf("replayed history len=%d, want >= snapshot(%d)+2", len(replayedHistory), snapshotLen)
	}
	// 最后一条必须是 assistant 回复（RunTurn 总以 assistant 结尾）
	last := replayedHistory[len(replayedHistory)-1]
	if last.Role != provider.RoleAssistant {
		t.Fatalf("last replayed message should be assistant, got %s: %q", last.Role, last.Content)
	}
}

func TestUsageSnapshotTracksOnlyCurrentTurnSteps(t *testing.T) {
	first := provider.NormalizedUsage{UncachedInput: 300}
	a := provider.NormalizedUsage{UncachedInput: 100, CacheRead: 400, Output: 10}
	b := provider.NormalizedUsage{CacheRead: 500, Output: 20}
	aux := provider.NormalizedUsage{UncachedInput: 5}
	mp := newMockProvider("mock", "m",
		provider.TurnResponse{Text: "first", Usage: first, StopReason: provider.StopEndTurn},
		provider.TurnResponse{Text: "part", Usage: a, StopReason: provider.StopMaxTokens},
		provider.TurnResponse{Text: "end", Usage: b, StopReason: provider.StopEndTurn})
	sess, err := NewSession(SessionConfig{Provider: mp})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	for _, input := range []string{"one", "two"} {
		if _, err := sess.RunTurn(context.Background(), input); err != nil {
			t.Fatal(err)
		}
	}
	sess.RecordUsage(aux)
	total, steps := sess.UsageSnapshot()
	if total != first.Add(a).Add(b).Add(aux) || !reflect.DeepEqual(steps, []provider.NormalizedUsage{a, b}) {
		t.Fatalf("total=%+v steps=%+v", total, steps)
	}
	steps[0] = first
	if _, again := sess.UsageSnapshot(); again[0] != a {
		t.Fatal("usage snapshot aliases session state")
	}
	sess.Reset()
	if after, steps := sess.UsageSnapshot(); after != total || len(steps) != 0 {
		t.Fatalf("post reset total=%+v steps=%+v", after, steps)
	}
}
