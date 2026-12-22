package rsi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiCountsArePrivateAndDeduplicated(t *testing.T) {
	dir := t.TempDir()
	data := `{"type":"session","id":"private"}
{"type":"message","message":{"role":"user","content":"private"}}
{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"connection failed private"}}
{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"connection failed private"}}
{"type":"message","message":{"role":"assistant","stopReason":"aborted"}}
{"type":"message","message":{"role":"user"}}
{"type":"message","message":{"role":"toolResult","toolName":"private_browser","isError":true,"content":[{"text":"validation error private"}]}}
{"type":"message","message":{"role":"toolResult","toolName":"private_browser_code","isError":true,"content":[{"text":"timeout private"}]}}
{"type":"message","message":{"role":"toolResult","toolName":"private_browser","isError":false}}
{"type":"message","message":{"role":"toolResult","toolName":"private","isError":false}}
{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"401 private"}}
`
	for _, n := range []string{"original", "copy"} {
		if err := os.WriteFile(filepath.Join(dir, n+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := AnalyzePi(dir)
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := json.Marshal(s)
	group := s.ToolFamilies["browser"]
	if s.ToolResults != 4 || s.ToolErrors != 2 || group.Results != 3 ||
		group.Errors != (FailureCount{Events: 2, Sessions: 1, Turns: 1}) ||
		group.BySignal["tool_validation"] != 1 || group.BySignal["tool_timeout"] != 1 ||
		s.ToolFamilies["other"].Results != 1 || s.ToolFamilies["other"].Errors.Events != 0 {
		t.Fatal("unexpected tool family counts")
	}
	if strings.Contains(string(summary), "private") || s.Sessions != 1 || s.UserTurns != 2 || s.Aborted != 1 || s.Signals["model_connection"] != (FailureCount{Events: 2, Sessions: 1, Turns: 1}) || s.Signals["tool_validation"].Events != 1 || s.Signals["model_401"].Events != 1 {
		t.Fatal(string(summary))
	}
}

func TestPiRetryIdentityAndTurnBoundary(t *testing.T) {
	dir := t.TempDir()
	raw := `{"type":"session","id":"no-leak"}
{"type":"message","message":{"role":"user"}}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"bash","id":"a","arguments":{"command":"no-leak"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"a","toolName":"bash","isError":true}}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"bash","id":"b","arguments":{"command":"changed"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"b","toolName":"bash"}}
{"type":"message","message":{"role":"user"}}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"bash","id":"c","arguments":{"command":"no-leak"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"c","toolName":"bash"}}
`
	if err := os.WriteFile(filepath.Join(dir, "pi.jsonl"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	stats, err := AnalyzePi(dir)
	out, _ := json.Marshal(stats)
	if err != nil || stats.MatchedErrors != 1 || stats.ChangedArgs != 1 || stats.ExactRetries != 0 || strings.Contains(string(out), "no-leak") {
		t.Fatal(err, string(out))
	}
}
