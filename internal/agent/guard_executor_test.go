package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func mustRegisterTool(t *testing.T, reg *tool.Registry, name string, fn tool.ToolFunc) {
	t.Helper()
	err := reg.Register(tool.ToolDef{
		Name:        name,
		Description: "test tool " + name,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler:     fn,
	})
	if err != nil {
		t.Fatalf("register tool %q: %v", name, err)
	}
}

func mustParseErrorPayload(t *testing.T, content string) toolErrorPayload {
	t.Helper()
	var p toolErrorPayload
	if err := json.Unmarshal([]byte(content), &p); err != nil {
		t.Fatalf("content %q is not valid JSON error payload: %v", content, err)
	}
	return p
}

func TestLoopGuard_StepLimit(t *testing.T) {
	cfg := DefaultLoopGuardConfig()
	cfg.MaxSteps = 3
	g := NewLoopGuard(cfg)

	if stop, reason := g.ShouldStop(); stop || reason != "" {
		t.Fatalf("fresh guard should not stop, got stop=%v reason=%q", stop, reason)
	}

	for i := 1; i <= 2; i++ {
		g.RecordStep(provider.NormalizedUsage{UncachedInput: 10})
		if stop, reason := g.ShouldStop(); stop {
			t.Fatalf("step %d should not stop yet, reason=%q", i, reason)
		}
	}

	g.RecordStep(provider.NormalizedUsage{UncachedInput: 10})
	stop, reason := g.ShouldStop()
	if !stop {
		t.Fatal("step 3 should trigger step limit")
	}
	if !strings.Contains(reason, "max steps reached (3/3)") {
		t.Fatalf("unexpected reason: %q", reason)
	}
	if stats := g.Stats(); stats.Steps != 3 {
		t.Fatalf("stats.Steps = %d, want 3", stats.Steps)
	}
}

func TestLoopGuard_WeightedBudgetSoftThreshold(t *testing.T) {
	t.Run("default 15 percent reserve", func(t *testing.T) {
		cfg := DefaultLoopGuardConfig()
		cfg.MaxSteps = 100
		cfg.MaxWeightedBudget = 1000
		// ReserveRatio left at zero so withDefaults fills in 0.15.
		g := NewLoopGuard(cfg)

		// Default output weight is 4.0: 200 output tokens = 800 weighted units.
		g.RecordStep(provider.NormalizedUsage{Output: 200})
		if stop, reason := g.ShouldStop(); stop {
			t.Fatalf("80%% of budget should not stop yet, reason=%q", reason)
		}
		if used := g.Stats().WeightedUsed; used != 800 {
			t.Fatalf("WeightedUsed = %v, want 800", used)
		}

		// +15 output tokens = +60 weighted units -> 860 >= 850 (85% soft threshold).
		// Must NOT need to reach 100% (1000).
		g.RecordStep(provider.NormalizedUsage{Output: 15})
		stop, reason := g.ShouldStop()
		if !stop {
			t.Fatal("expected soft threshold stop at 860/1000 (>= 85%%)")
		}
		if !strings.Contains(reason, "weighted token budget threshold reached") {
			t.Fatalf("unexpected reason: %q", reason)
		}
		if !strings.Contains(reason, "reserve 15%") {
			t.Fatalf("reason should mention 15%% reserve: %q", reason)
		}

		stats := g.Stats()
		if stats.WeightedUsed != 860 || stats.BudgetLimit != 1000 || stats.Steps != 2 {
			t.Fatalf("unexpected stats: %+v", stats)
		}
	})

	t.Run("exact soft boundary and custom reserve", func(t *testing.T) {
		cfg := LoopGuardConfig{
			MaxSteps:          100,
			MaxWeightedBudget: 1000,
			ReserveRatio:      0.20, // soft limit = 800
		}
		g := NewLoopGuard(cfg)

		// 199 output tokens = 796 weighted units (below 800).
		g.RecordStep(provider.NormalizedUsage{Output: 199})
		if stop, _ := g.ShouldStop(); stop {
			t.Fatal("796/1000 should be below 20%% reserve soft threshold (800)")
		}

		// 1 output token = +4 weighted units -> exactly 800, triggers stop.
		g.RecordStep(provider.NormalizedUsage{Output: 1})
		stop, reason := g.ShouldStop()
		if !stop {
			t.Fatal("exactly 800/1000 should trigger soft threshold")
		}
		if !strings.Contains(reason, "reserve 20%") {
			t.Fatalf("reason should mention 20%% reserve: %q", reason)
		}
	})

	t.Run("weights applied across token categories", func(t *testing.T) {
		cfg := LoopGuardConfig{
			MaxSteps:          100,
			MaxWeightedBudget: 1000,
			ReserveRatio:      0.15,
		}
		g := NewLoopGuard(cfg)
		// Uncached 100*1 + CacheRead 100*0.2 + CacheWrite 100*1.25 + Output 100*4 = 645.
		g.RecordStep(provider.NormalizedUsage{
			UncachedInput: 100,
			CacheRead:     100,
			CacheWrite:    100,
			Output:        100,
		})
		if used := g.Stats().WeightedUsed; used != 645 {
			t.Fatalf("WeightedUsed = %v, want 645", used)
		}
		if stop, _ := g.ShouldStop(); stop {
			t.Fatal("645/1000 should not trigger stop")
		}
	})
}

func TestLoopGuard_FingerprintKeyOrderWhitespaceInvariance(t *testing.T) {
	a := json.RawMessage(`{"b":2,"a":1}`)
	b := json.RawMessage(`{ "a" : 1 , "b" : 2 }`)

	ca := canonicalizeJSON(a)
	cb := canonicalizeJSON(b)
	if ca != `{"a":1,"b":2}` {
		t.Fatalf("canonical(a) = %q, want %q", ca, `{"a":1,"b":2}`)
	}
	if ca != cb {
		t.Fatalf("canonical forms differ: %q vs %q", ca, cb)
	}

	fpA := toolCallFingerprint("search", a)
	fpB := toolCallFingerprint("search", b)
	if fpA != fpB {
		t.Fatalf("fingerprints differ for equivalent JSON: %s vs %s", fpA, fpB)
	}

	// Different tool name or different value must change the fingerprint.
	if fpA == toolCallFingerprint("other_tool", a) {
		t.Fatal("fingerprint must include tool name")
	}
	if fpA == toolCallFingerprint("search", json.RawMessage(`{"a":1,"b":3}`)) {
		t.Fatal("fingerprint must include argument values")
	}
}

func TestLoopGuard_FingerprintBigIntegerPrecision(t *testing.T) {
	big := json.RawMessage(`{"snowflake_id":9007199254740993}`)
	small := json.RawMessage(`{"snowflake_id":9007199254740992}`)

	if got := canonicalizeJSON(big); got != `{"snowflake_id":9007199254740993}` {
		t.Fatalf("canonical big int = %q, want exact literal preserved", got)
	}
	if got := canonicalizeJSON(small); got != `{"snowflake_id":9007199254740992}` {
		t.Fatalf("canonical small int = %q, want exact literal preserved", got)
	}

	fpBig := toolCallFingerprint("lookup", big)
	fpSmall := toolCallFingerprint("lookup", small)
	if fpBig == fpSmall {
		t.Fatal("big integer fingerprints collided; UseNumber precision was lost")
	}

	// With key-order/whitespace variation the exact big integer still matches itself.
	fpBigReordered := toolCallFingerprint("lookup", json.RawMessage(`{ "snowflake_id" : 9007199254740993 }`))
	if fpBig != fpBigReordered {
		t.Fatalf("reordered equivalent big-int call got different fingerprint: %s vs %s", fpBig, fpBigReordered)
	}
}

func TestLoopGuard_SelfLoopBlocking(t *testing.T) {
	g := NewLoopGuard(DefaultLoopGuardConfig())
	args := json.RawMessage(`{"query":"same"}`)

	call1 := provider.ToolCall{ID: "call-1", Name: "search", Arguments: args}
	allowed, blocked := g.PartitionCalls([]provider.ToolCall{call1})
	if len(allowed) != 1 || len(blocked) != 0 {
		t.Fatalf("1st call: allowed=%d blocked=%d, want 1/0", len(allowed), len(blocked))
	}

	call2 := provider.ToolCall{ID: "call-2", Name: "search", Arguments: args}
	allowed, blocked = g.PartitionCalls([]provider.ToolCall{call2})
	if len(allowed) != 1 || len(blocked) != 0 {
		t.Fatalf("2nd call: allowed=%d blocked=%d, want 1/0", len(allowed), len(blocked))
	}

	call3 := provider.ToolCall{ID: "call-3", Name: "search", Arguments: json.RawMessage(`{ "query" : "same" }`)}
	allowed, blocked = g.PartitionCalls([]provider.ToolCall{call3})
	if len(allowed) != 0 || len(blocked) != 1 {
		t.Fatalf("3rd call: allowed=%d blocked=%d, want 0/1", len(allowed), len(blocked))
	}

	res := blocked[0]
	if res.CallID != "call-3" {
		t.Fatalf("blocked CallID = %q, want call-3", res.CallID)
	}
	if res.ToolName != "search" {
		t.Fatalf("blocked ToolName = %q, want search", res.ToolName)
	}
	if !res.IsError {
		t.Fatal("blocked result must have IsError=true")
	}

	var payload struct {
		Error     string `json:"error"`
		Retryable bool   `json:"retryable"`
		Hint      string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(res.Content), &payload); err != nil {
		t.Fatalf("blocked content is not valid JSON: %v", err)
	}
	if payload.Error != "repeated_call_blocked" {
		t.Fatalf("payload.Error = %q, want repeated_call_blocked", payload.Error)
	}
	if payload.Retryable {
		t.Fatal("repeated_call_blocked should be retryable=false")
	}
	if payload.Hint == "" {
		t.Fatal("repeated_call_blocked should include a hint")
	}

	if got := g.Stats().BlockedCalls; got != 1 {
		t.Fatalf("BlockedCalls = %d, want 1", got)
	}
}

func TestLoopGuard_PingPongLoopBlocking(t *testing.T) {
	g := NewLoopGuard(DefaultLoopGuardConfig())

	mk := func(id, name string, arg int) provider.ToolCall {
		return provider.ToolCall{
			ID:        id,
			Name:      name,
			Arguments: json.RawMessage(`{"n":` + string(rune('0'+arg)) + `}`),
		}
	}

	sequence := []provider.ToolCall{
		mk("a1", "toolA", 1),
		mk("b1", "toolB", 1),
		mk("a2", "toolA", 1),
		mk("b2", "toolB", 1),
		mk("a3", "toolA", 1),
	}

	var allowed []provider.ToolCall
	var blocked []provider.ToolResult
	for _, call := range sequence {
		a, b := g.PartitionCalls([]provider.ToolCall{call})
		allowed = append(allowed, a...)
		blocked = append(blocked, b...)
	}

	if len(allowed) != 4 {
		t.Fatalf("allowed = %d, want 4 (a1,b1,a2,b2)", len(allowed))
	}
	wantAllowedIDs := []string{"a1", "b1", "a2", "b2"}
	for i, want := range wantAllowedIDs {
		if allowed[i].ID != want {
			t.Fatalf("allowed[%d].ID = %q, want %q", i, allowed[i].ID, want)
		}
	}

	if len(blocked) != 1 {
		t.Fatalf("blocked = %d, want 1", len(blocked))
	}
	if blocked[0].CallID != "a3" || blocked[0].ToolName != "toolA" || !blocked[0].IsError {
		t.Fatalf("unexpected blocked result: %+v", blocked[0])
	}
	if !strings.Contains(blocked[0].Content, `"error":"repeated_call_blocked"`) {
		t.Fatalf("blocked content missing repeated_call_blocked: %q", blocked[0].Content)
	}
	if got := g.Stats().BlockedCalls; got != 1 {
		t.Fatalf("BlockedCalls = %d, want 1", got)
	}
}

func TestLoopGuard_NestedCanonicalization(t *testing.T) {
	in := json.RawMessage(`{
		"z": [ {"b": 2, "a": 1}, [3, {"d": 4, "c": 5}] ],
		"a": { "y": {"n": 2, "m": 1}, "x": true }
	}`)
	want := `{"a":{"x":true,"y":{"m":1,"n":2}},"z":[{"a":1,"b":2},[3,{"c":5,"d":4}]]}`
	if got := canonicalizeJSON(in); got != want {
		t.Fatalf("canonical nested JSON = %q, want %q", got, want)
	}

	// A differently ordered/whitespaced copy must yield the same fingerprint.
	reordered := json.RawMessage(`{"a":{"y":{"m":1,"n":2},"x":true},"z":[{"a":1,"b":2},[3,{"d":4,"c":5}]]}`)
	if toolCallFingerprint("nested", in) != toolCallFingerprint("nested", reordered) {
		t.Fatal("nested reordered JSON produced different fingerprint")
	}

	// Arrays are order-sensitive: swapping elements must change the fingerprint.
	swapped := json.RawMessage(`{"a":{"x":true,"y":{"m":1,"n":2}},"z":[{"a":3,"b":2},[3,{"c":5,"d":4}]]}`)
	if toolCallFingerprint("nested", in) == toolCallFingerprint("nested", swapped) {
		t.Fatal("different nested array element values must not collide")
	}

	// Empty args canonicalize to "{}"; invalid JSON falls back to trimmed raw text.
	if got := canonicalizeJSON(nil); got != "{}" {
		t.Fatalf("canonical(nil) = %q, want {}", got)
	}
	if got := canonicalizeJSON(json.RawMessage(`  {bad  `)); got != `{bad` {
		t.Fatalf("canonical(invalid) = %q, want trimmed raw text", got)
	}
}

func TestExecuteParallel_ConcurrentAndOrderPreserving(t *testing.T) {
	reg := tool.NewRegistry()
	for i, name := range []string{"sleep0", "sleep1", "sleep2"} {
		idx := i
		mustRegisterTool(t, reg, name, func(ctx context.Context, args json.RawMessage) (string, error) {
			time.Sleep(80 * time.Millisecond)
			return "result-" + string(rune('0'+idx)), nil
		})
	}

	calls := []provider.ToolCall{
		{ID: "call-0", Name: "sleep0", Arguments: json.RawMessage(`{}`)},
		{ID: "call-1", Name: "sleep1", Arguments: json.RawMessage(`{}`)},
		{ID: "call-2", Name: "sleep2", Arguments: json.RawMessage(`{}`)},
	}

	start := time.Now()
	results := ExecuteParallel(context.Background(), reg, calls, time.Second)
	elapsed := time.Since(start)

	if elapsed >= 180*time.Millisecond {
		t.Fatalf("parallel execution took %v, want < 180ms (3x80ms sequential would be 240ms)", elapsed)
	}
	if len(results) != len(calls) {
		t.Fatalf("len(results) = %d, want %d", len(results), len(calls))
	}
	for i, call := range calls {
		if results[i].CallID != call.ID || results[i].ToolName != call.Name {
			t.Fatalf("result[%d] pairing = (%q,%q), want (%q,%q)",
				i, results[i].CallID, results[i].ToolName, call.ID, call.Name)
		}
		if results[i].IsError {
			t.Fatalf("result[%d] unexpected error: %s", i, results[i].Content)
		}
		want := "result-" + string(rune('0'+i))
		if results[i].Content != want {
			t.Fatalf("result[%d].Content = %q, want %q", i, results[i].Content, want)
		}
	}
}

func TestExecuteParallel_UnknownTool(t *testing.T) {
	reg := tool.NewRegistry()
	calls := []provider.ToolCall{
		{ID: "call-unknown", Name: "does_not_exist", Arguments: json.RawMessage(`{}`)},
	}
	results := ExecuteParallel(context.Background(), reg, calls, time.Second)
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	res := results[0]
	if res.CallID != "call-unknown" || res.ToolName != "does_not_exist" {
		t.Fatalf("unexpected pairing: %+v", res)
	}
	if !res.IsError {
		t.Fatal("unknown tool result must have IsError=true")
	}
	p := mustParseErrorPayload(t, res.Content)
	if p.Error != "unknown_tool" {
		t.Fatalf("payload.Error = %q, want unknown_tool", p.Error)
	}
	if p.Retryable {
		t.Fatal("unknown_tool should be retryable=false")
	}
}

func TestExecuteParallel_InvalidJSONArguments(t *testing.T) {
	reg := tool.NewRegistry()
	var called atomic.Bool
	mustRegisterTool(t, reg, "echo", func(ctx context.Context, args json.RawMessage) (string, error) {
		called.Store(true)
		return string(args), nil
	})

	calls := []provider.ToolCall{
		{ID: "call-bad-json", Name: "echo", Arguments: json.RawMessage(`{"x":`)},
	}
	results := ExecuteParallel(context.Background(), reg, calls, time.Second)
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	res := results[0]
	if res.CallID != "call-bad-json" || res.ToolName != "echo" {
		t.Fatalf("unexpected pairing: %+v", res)
	}
	if !res.IsError {
		t.Fatal("invalid arguments result must have IsError=true")
	}
	p := mustParseErrorPayload(t, res.Content)
	if p.Error != "invalid_arguments" {
		t.Fatalf("payload.Error = %q, want invalid_arguments", p.Error)
	}
	if !p.Retryable {
		t.Fatal("invalid_arguments should be retryable=true")
	}
	if called.Load() {
		t.Fatal("tool handler must not run for invalid JSON arguments")
	}
}

func TestExecuteParallel_EmptyArgumentsNormalized(t *testing.T) {
	reg := tool.NewRegistry()
	mustRegisterTool(t, reg, "zero_arg", func(ctx context.Context, args json.RawMessage) (string, error) {
		return string(args), nil
	})

	calls := []provider.ToolCall{
		{ID: "call-nil", Name: "zero_arg", Arguments: nil},
		{ID: "call-whitespace", Name: "zero_arg", Arguments: json.RawMessage("  \n\t ")},
	}
	results := ExecuteParallel(context.Background(), reg, calls, time.Second)
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}
	for i, res := range results {
		if res.CallID != calls[i].ID || res.ToolName != calls[i].Name {
			t.Fatalf("result[%d] pairing mismatch: %+v", i, res)
		}
		if res.IsError {
			t.Fatalf("result[%d] unexpected error: %s", i, res.Content)
		}
		if res.Content != `{}` {
			t.Fatalf("result[%d].Content = %q, want normalized {}", i, res.Content)
		}
	}
}

func TestExecuteParallel_PanicRecoveryIsolated(t *testing.T) {
	reg := tool.NewRegistry()
	mustRegisterTool(t, reg, "boom", func(ctx context.Context, args json.RawMessage) (string, error) {
		panic("boom-exploded")
	})
	mustRegisterTool(t, reg, "ok", func(ctx context.Context, args json.RawMessage) (string, error) {
		return "still-alive", nil
	})

	calls := []provider.ToolCall{
		{ID: "call-panic", Name: "boom", Arguments: json.RawMessage(`{}`)},
		{ID: "call-ok", Name: "ok", Arguments: json.RawMessage(`{}`)},
	}
	results := ExecuteParallel(context.Background(), reg, calls, time.Second)
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}

	panicRes := results[0]
	if panicRes.CallID != "call-panic" || panicRes.ToolName != "boom" {
		t.Fatalf("unexpected panic result pairing: %+v", panicRes)
	}
	if !panicRes.IsError {
		t.Fatal("panic result must have IsError=true")
	}
	p := mustParseErrorPayload(t, panicRes.Content)
	if p.Error != "panic" {
		t.Fatalf("payload.Error = %q, want panic", p.Error)
	}
	if p.Retryable {
		t.Fatal("panic should be retryable=false")
	}
	if !strings.Contains(p.Message, "boom-exploded") {
		t.Fatalf("panic message = %q, want panic value included", p.Message)
	}

	okRes := results[1]
	if okRes.CallID != "call-ok" || okRes.IsError || okRes.Content != "still-alive" {
		t.Fatalf("sibling tool affected by panic: %+v", okRes)
	}
}

func TestExecuteParallel_SingleTimeoutIsolated(t *testing.T) {
	reg := tool.NewRegistry()
	mustRegisterTool(t, reg, "slow", func(ctx context.Context, args json.RawMessage) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	mustRegisterTool(t, reg, "fast", func(ctx context.Context, args json.RawMessage) (string, error) {
		time.Sleep(5 * time.Millisecond)
		return "fast-ok", nil
	})

	calls := []provider.ToolCall{
		{ID: "call-slow", Name: "slow", Arguments: json.RawMessage(`{}`)},
		{ID: "call-fast", Name: "fast", Arguments: json.RawMessage(`{}`)},
	}
	results := ExecuteParallel(context.Background(), reg, calls, 30*time.Millisecond)
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}

	slowRes := results[0]
	if slowRes.CallID != "call-slow" || slowRes.ToolName != "slow" {
		t.Fatalf("unexpected slow result pairing: %+v", slowRes)
	}
	if !slowRes.IsError {
		t.Fatal("timeout result must have IsError=true")
	}
	p := mustParseErrorPayload(t, slowRes.Content)
	if p.Error != "timeout" {
		t.Fatalf("payload.Error = %q, want timeout", p.Error)
	}
	if !p.Retryable {
		t.Fatal("timeout should be retryable=true")
	}

	fastRes := results[1]
	if fastRes.CallID != "call-fast" || fastRes.IsError || fastRes.Content != "fast-ok" {
		t.Fatalf("fast sibling should succeed despite slow timeout: %+v", fastRes)
	}
}

func TestMergeResultsInOrder_StitchesMixedResults(t *testing.T) {
	original := []provider.ToolCall{
		{ID: "c1", Name: "toolA", Arguments: json.RawMessage(`{}`)},
		{ID: "c2", Name: "toolB", Arguments: json.RawMessage(`{}`)},
		{ID: "c3", Name: "toolC", Arguments: json.RawMessage(`{}`)},
		{ID: "c4", Name: "toolD", Arguments: json.RawMessage(`{}`)},
	}

	// Executed results arrive out of order because of parallelism.
	executed := []provider.ToolResult{
		{CallID: "c3", ToolName: "toolC", Content: "out-c3"},
		{CallID: "c1", ToolName: "toolA", Content: "out-c1"},
		{CallID: "c4", ToolName: "toolD", Content: "out-c4"},
	}
	blocked := []provider.ToolResult{
		{
			CallID:   "c2",
			ToolName: "toolB",
			IsError:  true,
			Content:  `{"error":"repeated_call_blocked","retryable":false}`,
		},
	}

	merged := MergeResultsInOrder(original, executed, blocked)
	if len(merged) != len(original) {
		t.Fatalf("len(merged) = %d, want %d", len(merged), len(original))
	}

	wantContent := []string{"out-c1", `{"error":"repeated_call_blocked","retryable":false}`, "out-c3", "out-c4"}
	wantIsError := []bool{false, true, false, false}
	for i, tc := range original {
		if merged[i].CallID != tc.ID {
			t.Fatalf("merged[%d].CallID = %q, want %q", i, merged[i].CallID, tc.ID)
		}
		if merged[i].ToolName != tc.Name {
			t.Fatalf("merged[%d].ToolName = %q, want %q", i, merged[i].ToolName, tc.Name)
		}
		if merged[i].Content != wantContent[i] {
			t.Fatalf("merged[%d].Content = %q, want %q", i, merged[i].Content, wantContent[i])
		}
		if merged[i].IsError != wantIsError[i] {
			t.Fatalf("merged[%d].IsError = %v, want %v", i, merged[i].IsError, wantIsError[i])
		}
	}
}

func TestMergeResultsInOrder_MissingResultFallback(t *testing.T) {
	original := []provider.ToolCall{
		{ID: "c1", Name: "toolA"},
		{ID: "c2", Name: "toolB"},
	}
	executed := []provider.ToolResult{
		{CallID: "c1", ToolName: "toolA", Content: "ok"},
	}

	merged := MergeResultsInOrder(original, executed, nil)
	if len(merged) != 2 {
		t.Fatalf("len(merged) = %d, want 2", len(merged))
	}
	if merged[0].CallID != "c1" || merged[0].IsError || merged[0].Content != "ok" {
		t.Fatalf("unexpected merged[0]: %+v", merged[0])
	}
	if merged[1].CallID != "c2" || merged[1].ToolName != "toolB" || !merged[1].IsError {
		t.Fatalf("missing result for c2 should synthesize error: %+v", merged[1])
	}
	p := mustParseErrorPayload(t, merged[1].Content)
	if p.Error != "missing_result" {
		t.Fatalf("payload.Error = %q, want missing_result", p.Error)
	}
}

func TestToolProgressBeforeBatchCompletion(t *testing.T) {
	reg := tool.NewRegistry()
	release := make(chan struct{})
	mustRegisterTool(t, reg, "slow", func(ctx context.Context, _ json.RawMessage) (string, error) {
		select {
		case <-release:
			return "first", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	mustRegisterTool(t, reg, "fast", func(context.Context, json.RawMessage) (string, error) { return "second", nil })
	calls := []provider.ToolCall{{ID: "a", Name: "slow"}, {ID: "b", Name: "fast"}}
	var order []string
	s, err := NewSession(SessionConfig{Provider: newMockProvider("mock", "test", provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: calls}, completeText("done")), Registry: reg, ToolTimeout: 2 * time.Second, OnEvent: func(ev TurnEvent) {
		if ev.Kind == "tool_progress" {
			item := ev.Tools[0]
			order = append(order, item.CallID)
			if item.CallID == "b" {
				close(release)
			}
		}
		if ev.Kind == "tool_done" {
			if len(ev.Tools) != 2 || ev.Tools[0].Output != "first" || ev.Tools[1].Output != "second" {
				t.Errorf("unordered results: %+v", ev.Tools)
			}
			order = append(order, "done")
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.RunTurn(t.Context(), "read both"); err != nil || strings.Join(order, ",") != "b,a,done" {
		t.Fatal(order, err)
	}
}
