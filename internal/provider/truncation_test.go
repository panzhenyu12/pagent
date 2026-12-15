package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/responses"
	"google.golang.org/genai"
)

// 回归：熔断收尾请求保留工具声明但强制 tool_choice=none，四家协议均需正确落到线上参数。
func TestAllProviders_DisableToolUseKeepsToolsWithChoiceNone(t *testing.T) {
	req := TurnRequest{
		SystemPrompt:   "sys",
		Tools:          sampleTools(),
		Messages:       []Message{NewUserMessage("总结")},
		DisableToolUse: true,
	}

	chat, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	assertWireContains(t, "openai_chat", chat, `"tool_choice":"none"`, `"tools":[`)

	resp, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatal(err)
	}
	assertWireContains(t, "openai_responses", resp, `"tool_choice":"none"`, `"tools":[`)

	anth, err := buildAnthropicParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	assertWireContains(t, "anthropic", anth, `"tool_choice":{"type":"none"}`, `"tools":[`)

	_, gemCfg, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(gemCfg.Tools) == 0 || gemCfg.ToolConfig == nil || gemCfg.ToolConfig.FunctionCallingConfig.Mode != genai.FunctionCallingConfigModeNone {
		t.Fatalf("gemini: expected tools kept with mode NONE, got tools=%d cfg=%+v", len(gemCfg.Tools), gemCfg.ToolConfig)
	}

	// 普通工具步不得携带 tool_choice
	req.DisableToolUse = false
	chat, err = buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(chat); strings.Contains(string(b), "tool_choice") {
		t.Fatalf("normal step must not set tool_choice: %s", b)
	}
}

// 回归：输出被 max_tokens 截断时，半截工具调用必须被丢弃并上报 StopMaxTokens，而不是以残缺参数执行。
func TestParse_TruncatedToolCallsDroppedAndReportMaxTokens(t *testing.T) {
	t.Run("openai_chat", func(t *testing.T) {
		var c openai.ChatCompletion
		mustUnmarshal(t, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"length",
			"message":{"role":"assistant","content":"写入中",
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"a.go\",\"content\":\"pack"}}]}}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`, &c)
		resp, err := parseOpenAIChatResponse("m", "", &c)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopMaxTokens {
			t.Fatalf("got calls=%d stop=%s", len(resp.ToolCalls), resp.StopReason)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		var msg anthropic.Message
		mustUnmarshal(t, `{"id":"m1","type":"message","role":"assistant","model":"m","stop_reason":"max_tokens",
			"content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"t1","name":"write_file","input":{"path":"a.go"}}],
			"usage":{"input_tokens":10,"output_tokens":5}}`, &msg)
		// 真实 SDK 流式 Accumulate 会把截断的半截 input 替换成 "{}"（合法 JSON），因此必须按「末尾调用」丢弃
		resp, err := parseAnthropicResponse("m", "", &msg)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopMaxTokens || resp.Text != "ok" {
			t.Fatalf("got calls=%d stop=%s text=%q", len(resp.ToolCalls), resp.StopReason, resp.Text)
		}
	})

	t.Run("openai_responses", func(t *testing.T) {
		var r responses.Response
		mustUnmarshal(t, `{"id":"r1","object":"response","model":"m","status":"incomplete",
			"incomplete_details":{"reason":"max_output_tokens"},
			"output":[{"type":"function_call","id":"fc1","call_id":"c1","name":"write_file","arguments":"{\"path\":\"a.go\",\"con","status":"incomplete"}],
			"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}`, &r)
		resp, err := parseOpenAIResponsesResponse("m", "", &r)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 0 || resp.StopReason != StopMaxTokens {
			t.Fatalf("got calls=%d stop=%s", len(resp.ToolCalls), resp.StopReason)
		}
	})

	t.Run("complete_calls_survive_truncation", func(t *testing.T) {
		calls := []ToolCall{
			{ID: "ok", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`)},
			{ID: "bad", Name: "read_file", Arguments: json.RawMessage(`{"path":`)},
			{ID: "cut", Name: "write_file", Arguments: json.RawMessage(`{}`)}, // 末尾调用即便是合法 JSON 也视为被截断
		}
		kept, stop, decided := dropTruncatedToolCalls(calls, true)
		if !decided || stop != StopToolUse || len(kept) != 1 || kept[0].ID != "ok" {
			t.Fatalf("got kept=%+v stop=%s decided=%v", kept, stop, decided)
		}
	})
}

func assertWireContains(t *testing.T, label string, params any, wants ...string) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wants {
		if !strings.Contains(string(b), w) {
			t.Fatalf("%s: wire JSON missing %s\n%s", label, w, b)
		}
	}
}

func mustUnmarshal(t *testing.T, raw string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
}
