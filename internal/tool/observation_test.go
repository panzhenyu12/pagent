package tool

import (
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestObserveExecutionEnvelope(t *testing.T) {
	for _, tc := range []struct {
		raw, body string
		status    Status
	}{
		{"exit_code: 0\nrecord", "record", Succeeded},
		{"exit_code: 2\nfailure", "failure", Failed},
		{"[output truncated: large]\n--- HEAD PREVIEW ---\nexit_code: 1\nfirst\n\n--- TAIL PREVIEW ---\nlast", "first\nlast", Failed},
		{"[output truncated (large)]\n--- HEAD ---\nexit_code: 0\nfirst\n--- TAIL ---\nlast", "first\nlast", Succeeded},
		{"exit_code: x", "exit_code: x", Unknown},
		{"ok", "ok", Unknown},
	} {
		r := provider.ToolResult{ToolName: "exec", Content: tc.raw}
		if body, status := Observe(r); status != tc.status || body != tc.body {
			t.Errorf("%q: %q %v", tc.raw, body, status)
		}
		r.IsError = true
		if Successful(r) {
			t.Error("ignored error")
		}
	}
	if !Successful(provider.ToolResult{ToolName: "read_file", Content: "exit_code: 2"}) {
		t.Error("parsed ordinary data as command metadata")
	}
}

func TestInterruptedOperationDoesNotProvideEvidence(t *testing.T) {
	for _, code := range []string{"timeout", "canceled", "user_denied", "guard_blocked", "missing_result"} {
		r := provider.ToolResult{ToolName: "lookup", IsError: true, Content: `{"error":"` + code + `","message":"do not learn from this"}`}
		if body, s := Observe(r); s != Unknown || body != "" {
			t.Fatal(code, body, s)
		}
		r.IsError = false
		if !Successful(r) {
			t.Fatal("data treated as a runtime error")
		}
	}
}
