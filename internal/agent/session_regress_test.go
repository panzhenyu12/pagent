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
			// 新增：保留的尾行(0/1) + user + assistant
			if got, want := len(after), len(before)+tc.wantExtra+2; got != want {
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
