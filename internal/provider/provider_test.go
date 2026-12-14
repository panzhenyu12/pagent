package provider

import (
	"encoding/json"
	"math"
	"testing"
)

func TestNormalizedUsageAccounting(t *testing.T) {
	u1 := NormalizedUsage{
		UncachedInput: 1000,
		CacheRead:     4000,
		CacheWrite:    0,
		Output:        500,
		Reasoning:     200, // 已包含在 Output 中，不应重复计入 TotalTokens
	}
	u2 := NormalizedUsage{
		UncachedInput: 500,
		CacheRead:     3500,
		CacheWrite:    1000,
		Output:        300,
		Reasoning:     0,
	}

	if got := u1.TotalInput(); got != 5000 {
		t.Fatalf("u1.TotalInput() = %d, want 5000", got)
	}
	if got := u1.TotalTokens(); got != 5500 {
		t.Fatalf("u1.TotalTokens() = %d, want 5500 (Reasoning must not be double-counted)", got)
	}
	if got := u1.CacheHitRatio(); math.Abs(got-0.8) > 1e-9 {
		t.Fatalf("u1.CacheHitRatio() = %v, want 0.8", got)
	}

	sum := u1.Add(u2)
	if sum.UncachedInput != 1500 || sum.CacheRead != 7500 || sum.CacheWrite != 1000 || sum.Output != 800 || sum.Reasoning != 200 {
		t.Fatalf("unexpected sum usage: %+v", sum)
	}

	w := DefaultUsageWeights()
	// 1500*1.0 + 7500*0.2 + 1000*1.25 + 800*4.0 = 1500 + 1500 + 1250 + 3200 = 7450
	if got := sum.WeightedUnits(w); math.Abs(got-7450.0) > 1e-9 {
		t.Fatalf("sum.WeightedUnits() = %v, want 7450.0", got)
	}
}

func TestCacheHitRatioZeroSafe(t *testing.T) {
	var zero NormalizedUsage
	if got := zero.CacheHitRatio(); got != 0 {
		t.Fatalf("zero.CacheHitRatio() = %v, want 0", got)
	}
}

func TestMessageConstructorsDefensiveCopy(t *testing.T) {
	resp := TurnResponse{
		Text: "checking files",
		ToolCalls: []ToolCall{
			{ID: "call_1", Name: "rg_search", Arguments: json.RawMessage(`{"pattern":"TODO"}`)},
		},
		ProviderMeta: &ProviderMeta{
			Provider:   "openai_responses",
			Model:      "gpt-4.1",
			ResponseID: "resp_123",
		},
	}

	msg := NewAssistantMessage(resp)
	// 修改原始切片和指针，确认 Message 内部副本不受污染（保护历史不可变性）
	resp.ToolCalls[0].Name = "mutated"
	resp.ProviderMeta.ResponseID = "mutated"

	if msg.ToolCalls[0].Name != "rg_search" {
		t.Fatalf("ToolCalls was aliased, got %q", msg.ToolCalls[0].Name)
	}
	if msg.ProviderMeta.ResponseID != "resp_123" {
		t.Fatalf("ProviderMeta was aliased, got %q", msg.ProviderMeta.ResponseID)
	}

	results := []ToolResult{{CallID: "call_1", ToolName: "rg_search", Content: "ok"}}
	toolMsg := NewToolResultsMessage(results)
	results[0].Content = "mutated"
	if toolMsg.ToolResults[0].Content != "ok" {
		t.Fatalf("ToolResults was aliased, got %q", toolMsg.ToolResults[0].Content)
	}
}

func TestHashSystemPromptDeterministic(t *testing.T) {
	h1 := HashSystemPrompt("You are a helpful coding agent.")
	h2 := HashSystemPrompt("You are a helpful coding agent.")
	h3 := HashSystemPrompt("You are a different agent.")
	if h1 != h2 {
		t.Fatalf("expected deterministic hash, got %q vs %q", h1, h2)
	}
	if h1 == h3 {
		t.Fatalf("expected different hashes for different prompts")
	}
	if len(h1) != 16 {
		t.Fatalf("expected 16 hex chars, got len=%d (%q)", len(h1), h1)
	}
}
