package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openai/openai-go/packages/param"
)

func temperatureRequest(temperature *float64) TurnRequest {
	return TurnRequest{
		SystemPrompt: "You are a helpful agent.",
		Messages:     []Message{NewUserMessage("hi")},
		Temperature:  temperature,
	}
}

// buildAll 一次性构建四家适配器的请求参数：前三家返回 wire JSON，Gemini 返回 GenerateContentConfig.Temperature。
func buildAll(t *testing.T, req TurnRequest) (chat, responsesParams, anthropicParams []byte, geminiTemperature *float32) {
	t.Helper()
	chatParams, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatalf("buildOpenAIChatParams: %v", err)
	}
	respParams, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatalf("buildOpenAIResponsesParams: %v", err)
	}
	anthParams, err := buildAnthropicParams("claude-sonnet-4-5", req)
	if err != nil {
		t.Fatalf("buildAnthropicParams: %v", err)
	}
	_, gemCfg, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatalf("buildGeminiRequest: %v", err)
	}
	chat, _ = json.Marshal(chatParams)
	responsesParams, _ = json.Marshal(respParams)
	anthropicParams, _ = json.Marshal(anthParams)
	return chat, responsesParams, anthropicParams, gemCfg.Temperature
}

// 显式 0.0 必须真正出现在 wire JSON 里，不能被 omitzero/omitempty 当成零值吞掉。
func TestAllProviders_TemperatureZeroIsExplicit(t *testing.T) {
	zero := 0.0
	chat, resp, anth, gemTemp := buildAll(t, temperatureRequest(&zero))
	for name, wire := range map[string][]byte{"openai_chat": chat, "openai_responses": resp, "anthropic": anth} {
		if !strings.Contains(string(wire), `"temperature":0`) {
			t.Fatalf("%s wire JSON must carry explicit temperature 0, got: %s", name, wire)
		}
	}
	if gemTemp == nil || *gemTemp != 0 {
		t.Fatalf("gemini Temperature = %v, want explicit 0", gemTemp)
	}
}

func TestAllProviders_TemperatureExplicitValue(t *testing.T) {
	want := 0.7
	req := temperatureRequest(&want)

	chatParams, err := buildOpenAIChatParams("deepseek-flash", req)
	if err != nil {
		t.Fatalf("buildOpenAIChatParams: %v", err)
	}
	if param.IsOmitted(chatParams.Temperature) || chatParams.Temperature.Value != want {
		t.Fatalf("openai_chat Temperature = %+v, want %v", chatParams.Temperature, want)
	}
	respParams, err := buildOpenAIResponsesParams("gpt-6.3-astra", false, req)
	if err != nil {
		t.Fatalf("buildOpenAIResponsesParams: %v", err)
	}
	if param.IsOmitted(respParams.Temperature) || respParams.Temperature.Value != want {
		t.Fatalf("openai_responses Temperature = %+v, want %v", respParams.Temperature, want)
	}
	anthParams, err := buildAnthropicParams("claude-sonnet-4-5", req)
	if err != nil {
		t.Fatalf("buildAnthropicParams: %v", err)
	}
	anthWire, _ := json.Marshal(anthParams)
	if !strings.Contains(string(anthWire), `"temperature":0.7`) {
		t.Fatalf("anthropic wire JSON must carry temperature 0.7, got: %s", anthWire)
	}
	_, gemCfg, err := buildGeminiRequest(req)
	if err != nil {
		t.Fatalf("buildGeminiRequest: %v", err)
	}
	if gemCfg.Temperature == nil || *gemCfg.Temperature != float32(want) {
		t.Fatalf("gemini Temperature = %v, want %v", gemCfg.Temperature, float32(want))
	}
}

// nil 表示沿用 Provider 默认值：四家适配器都不得在 wire 上出现 temperature。
func TestAllProviders_TemperatureOmittedWhenNil(t *testing.T) {
	chat, resp, anth, gemTemp := buildAll(t, temperatureRequest(nil))
	for name, wire := range map[string][]byte{"openai_chat": chat, "openai_responses": resp, "anthropic": anth} {
		if strings.Contains(string(wire), `"temperature"`) {
			t.Fatalf("%s wire JSON must not carry temperature when nil, got: %s", name, wire)
		}
	}
	if gemTemp != nil {
		t.Fatalf("gemini Temperature should stay nil, got %v", *gemTemp)
	}
}

// Anthropic 在启用扩展思考时拒绝自定义 temperature：此时必须省略，其余档位照常透传。
func TestAnthropic_TemperatureOmittedWhenThinkingEnabled(t *testing.T) {
	zero := 0.0
	for _, level := range []ThinkingLevel{ThinkingLow, ThinkingMedium, ThinkingHigh} {
		req := temperatureRequest(&zero)
		req.ThinkingLevel = level
		params, err := buildAnthropicParams("claude-sonnet-4-5", req)
		if err != nil {
			t.Fatalf("buildAnthropicParams(%q): %v", level, err)
		}
		if params.Thinking.OfEnabled == nil {
			t.Fatalf("thinking level %q should enable extended thinking", level)
		}
		wire, _ := json.Marshal(params)
		if strings.Contains(string(wire), `"temperature"`) {
			t.Fatalf("thinking level %q must omit temperature, got: %s", level, wire)
		}
	}
	for _, level := range []ThinkingLevel{ThinkingOff, ThinkingAuto, ""} {
		req := temperatureRequest(&zero)
		req.ThinkingLevel = level
		params, err := buildAnthropicParams("claude-sonnet-4-5", req)
		if err != nil {
			t.Fatalf("buildAnthropicParams(%q): %v", level, err)
		}
		wire, _ := json.Marshal(params)
		if !strings.Contains(string(wire), `"temperature":0`) {
			t.Fatalf("thinking level %q should pass explicit temperature 0, got: %s", level, wire)
		}
	}
}
