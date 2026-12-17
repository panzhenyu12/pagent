package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestStripDSMLMarkup(t *testing.T) {
	cases := []struct {
		name        string
		in          string
		wantClean   string
		wantStrip   bool
	}{
		{
			name:      "doubled spaced ASCII pipe DSML block (actual deepseek-flash relay output)",
			in:        `<| | DSML | | calls> <| | DSML | | invoke name="exec"> <| | DSML | | parameter name="command" string="true">ls</| | DSML | | parameter> </| | DSML | | invoke> </| | DSML | | calls>`,
			wantClean: "",
			wantStrip: true,
		},
		{
			name:      "spaced ASCII pipe DSML block (deepseek-flash relay)",
			in:        `< | DSML | calls> < | DSML | invoke name="exec"> < | DSML | parameter name="command" string="true">ls</ | DSML | parameter> </ | DSML | invoke> </ | DSML | calls>`,
			wantClean: "",
			wantStrip: true,
		},
		{
			name:      "full-width pipe DSML block after prose",
			in:        "已定位根因：连接池耗尽。\n<｜DSML｜function_calls><｜DSML｜invoke name=\"exec\"></｜DSML｜invoke></｜DSML｜function_calls>",
			wantClean: "已定位根因：连接池耗尽。",
			wantStrip: true,
		},
		{
			name:      "unclosed truncated DSML tail",
			in:        "结论如下：\n<|DSML|calls><|DSML|invoke name=\"read_file\">",
			wantClean: "结论如下：",
			wantStrip: true,
		},
		{
			name:      "legacy deepseek tool_calls_begin block",
			in:        "摘要<｜tool▁calls▁begin｜>{\"name\":\"exec\"}<｜tool▁calls▁end｜>",
			wantClean: "摘要",
			wantStrip: true,
		},
		{
			name:      "normal prose with HTML and comparisons untouched",
			in:        "当 a < b 时，渲染 <div>ok</div> 且 pipeline |= \"http-err\"。",
			wantClean: "当 a < b 时，渲染 <div>ok</div> 且 pipeline |= \"http-err\"。",
			wantStrip: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, stripped := stripDSMLMarkup(tc.in)
			if stripped != tc.wantStrip || got != tc.wantClean {
				t.Fatalf("stripDSMLMarkup(%q) = (%q, %v), want (%q, %v)", tc.in, got, stripped, tc.wantClean, tc.wantStrip)
			}
		})
	}
}

func TestDSMLDeltaFilter_ChunkedStreaming(t *testing.T) {
	var streamed strings.Builder
	f := newDSMLDeltaFilter(func(d provider.StreamDelta) {
		if d.Kind == provider.DeltaText {
			streamed.WriteString(d.Text)
		}
	})

	chunks := []string{
		"结论：a < b 且 <div>ok</div>\n",
		"<",
		"| | ",
		"DSML",
		` | | calls> <| | DSML | | invoke name="exec">ls</| | DSML | | calls>`,
	}
	for _, c := range chunks {
		f.OnDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: c})
	}
	f.Flush()

	want := "结论：a < b 且 <div>ok</div>\n"
	if got := streamed.String(); got != want {
		t.Fatalf("streamed = %q, want %q", got, want)
	}
}

// streamingMockProvider replays scripted responses and invokes req.OnDelta chunk-by-chunk.
type streamingMockProvider struct {
	name      string
	model     string
	responses []provider.TurnResponse
	chunks    [][]string
	requests  []provider.TurnRequest
	idx       int
}

func (m *streamingMockProvider) Name() string  { return m.name }
func (m *streamingMockProvider) Model() string { return m.model }
func (m *streamingMockProvider) Complete(_ context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	m.requests = append(m.requests, req)
	i := m.idx
	m.idx++
	resp := m.responses[i]
	if req.OnDelta != nil && i < len(m.chunks) {
		for _, ch := range m.chunks[i] {
			req.OnDelta(provider.StreamDelta{Kind: provider.DeltaText, Text: ch})
		}
	}
	return resp, nil
}

func TestGuardStop_DSMLOnlyOutputRetriesWithPlainTextAISummary(t *testing.T) {
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "exec",
		Description: "run command",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		RiskLevel:   tool.RiskReadOnly,
		Handler:     func(ctx context.Context, args json.RawMessage) (string, error) { return "log line: channel #11 500", nil },
	}); err != nil {
		t.Fatal(err)
	}

	dsmlLeak := `< | DSML | calls> < | DSML | invoke name="exec"> < | DSML | parameter name="command" string="true">cat a.log</ | DSML | parameter> </ | DSML | invoke> </ | DSML | calls>`
	mp := &streamingMockProvider{
		name:  "openai_chat",
		model: "deepseek-flash",
		responses: []provider.TurnResponse{
			// Step 1: tool call (hits max_steps=1)
			{
				StopReason: provider.StopToolUse,
				ToolCalls:  []provider.ToolCall{{ID: "c1", Name: "exec", Arguments: json.RawMessage(`{"command":"grep err"}`)}},
			},
			// Step 2 (finishWithoutTools attempt 0): gateway ignores tool_choice=none and leaks DSML
			{
				StopReason: provider.StopEndTurn,
				Text:       dsmlLeak,
			},
			// Step 3 (plain-text fallback retry, Tools=nil): AI produces the real summary
			{
				StopReason: provider.StopEndTurn,
				Text:       "排查结论：已确认是上游 channel #11 返回 500。",
			},
			// Next user turn: tool use works normally
			{
				StopReason: provider.StopEndTurn,
				Text:       "下一轮正常回复",
			},
		},
		chunks: [][]string{
			nil,
			{"<", " | DSML | calls> ", `< | DSML | invoke name="exec">cat a.log</ | DSML | invoke> </ | DSML | calls>`},
			{"排查结论：", "已确认是上游 channel #11 返回 500。"},
			{"下一轮正常回复"},
		},
	}

	var streamed strings.Builder
	sess, err := NewSession(SessionConfig{
		Provider: mp,
		Registry: reg,
		GuardConfig: LoopGuardConfig{
			MaxSteps:          1,
			MaxWeightedBudget: 1_000_000,
			ReserveRatio:      0.15,
			MaxRepeatCalls:    3,
			Weights:           provider.DefaultUsageWeights(),
		},
		OnDelta: func(d provider.StreamDelta) {
			if d.Kind == provider.DeltaText {
				streamed.WriteString(d.Text)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "帮我排查线上 500")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if !res.StoppedByGuard {
		t.Fatalf("expected StoppedByGuard=true")
	}
	wantSummary := "排查结论：已确认是上游 channel #11 返回 500。"
	if res.Answer != wantSummary {
		t.Fatalf("Answer = %q, want %q", res.Answer, wantSummary)
	}
	if strings.Contains(streamed.String(), "DSML") {
		t.Fatalf("DSML markup leaked to OnDelta stream: %q", streamed.String())
	}
	if streamed.String() != wantSummary {
		t.Fatalf("streamed text = %q, want %q", streamed.String(), wantSummary)
	}

	// Verify 3 requests in Turn 1: loop step, finish attempt 0 (with Tools + ephemeral notice), plain-text retry (Tools=nil).
	if len(mp.requests) != 3 {
		t.Fatalf("expected 3 provider calls in turn 1, got %d", len(mp.requests))
	}
	retryReq := mp.requests[2]
	if len(retryReq.Tools) != 0 || !retryReq.DisableToolUse {
		t.Fatalf("expected plain-text retry to omit Tools and set DisableToolUse, got tools=%d disable=%v", len(retryReq.Tools), retryReq.DisableToolUse)
	}
	if len(retryReq.Messages) != 1 || retryReq.Messages[0].Role != provider.RoleUser || !strings.Contains(retryReq.Messages[0].Content, "channel #11 500") {
		t.Fatalf("expected plain-text retry to carry transcript summary prompt, got %+v", retryReq.Messages)
	}

	// Verify canonical history contains neither DSML nor the ephemeral guard-stop notice.
	for i, m := range sess.History() {
		if strings.Contains(m.Content, "DSML") {
			t.Fatalf("DSML leaked into history[%d]: %q", i, m.Content)
		}
		if strings.Contains(m.Content, "Tool execution is paused") {
			t.Fatalf("ephemeral guard notice leaked into history[%d]: %q", i, m.Content)
		}
	}

	// Next turn must see clean history without any guard-stop notice.
	res2, err := sess.RunTurn(context.Background(), "继续查")
	if err != nil {
		t.Fatalf("second turn failed: %v", err)
	}
	if res2.Answer != "下一轮正常回复" {
		t.Fatalf("unexpected second turn answer: %q", res2.Answer)
	}
}

func TestGuardStop_FallbackOnlyWhenPlainTextRetryAlsoEmpty(t *testing.T) {
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{
		Name:        "exec",
		Description: "run command",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		RiskLevel:   tool.RiskReadOnly,
		Handler:     func(ctx context.Context, args json.RawMessage) (string, error) { return "ok", nil },
	}); err != nil {
		t.Fatal(err)
	}

	mp := newMockProvider("openai_chat", "deepseek-flash",
		provider.TurnResponse{
			StopReason: provider.StopToolUse,
			ToolCalls:  []provider.ToolCall{{ID: "c1", Name: "exec", Arguments: json.RawMessage(`{}`)}},
		},
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       `< | DSML | calls>< | DSML | invoke name="exec"></ | DSML | invoke></ | DSML | calls>`,
		},
		provider.TurnResponse{
			StopReason: provider.StopEndTurn,
			Text:       `<｜DSML｜function_calls><｜DSML｜invoke name="exec"></｜DSML｜invoke></｜DSML｜function_calls>`,
		},
	)

	sess, err := NewSession(SessionConfig{
		Provider: mp,
		Registry: reg,
		GuardConfig: LoopGuardConfig{
			MaxSteps:          1,
			MaxWeightedBudget: 1_000_000,
			ReserveRatio:      0.15,
			MaxRepeatCalls:    3,
			Weights:           provider.DefaultUsageWeights(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := sess.RunTurn(context.Background(), "查一下")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if strings.Contains(res.Answer, "DSML") {
		t.Fatalf("DSML leaked into fallback answer: %q", res.Answer)
	}
	if !strings.Contains(res.Answer, "已触发护栏熔断") {
		t.Fatalf("expected non-empty fallback notice when both attempts failed to emit prose, got %q", res.Answer)
	}
}
