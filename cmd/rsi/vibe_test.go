package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestVibeBridge(t *testing.T) {
	var out bytes.Buffer
	tool := vibeTool(json.NewDecoder(strings.NewReader(`"remote result"`)), json.NewEncoder(&out))
	ctx := context.Background()
	for _, bad := range []string{`{"command":null}`, `[]`, `{"command":1}`} {
		if _, err := tool.Handler(ctx, json.RawMessage(bad)); err == nil {
			t.Fatal("invalid command sent")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	req := json.RawMessage(`{"command":"echo hello","untrusted":"ignored"}`)
	if _, err := tool.Handler(canceled, req); err == nil || out.Len() != 0 {
		t.Fatal("bridge emitted before validation")
	}
	got, err := tool.Handler(ctx, req)
	if err != nil || got != "remote result" || out.String() != `{"command":"echo hello"}`+"\n" {
		t.Fatalf("bridge %q %q %v", got, out.String(), err)
	}
}

func TestVibeRejectsUnsafeTrialName(t *testing.T) {
	for _, name := range []string{"", "../00-auto", "00-auto/../x", "01-reference"} {
		if err := runVibe(context.Background(), []string{"-name", name}, strings.NewReader(""), io.Discard); err == nil || err.Error() != "invalid trial" {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestTrialMemoryIsOptionalAndLocal(t *testing.T) {
	var trial, another trialMemory
	save := trial.tool()
	ctx := context.Background()
	if save.Name != "save_experience" || len(trial.snapshot()) != 0 {
		t.Fatal("unexpected initial state")
	}
	for _, bad := range []string{`{}`, `{"note":" "}`, `{"note":"` + strings.Repeat("x", 4097) + `"}`} {
		if _, err := save.Handler(ctx, json.RawMessage(bad)); err == nil {
			t.Fatal("invalid note accepted")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	note := json.RawMessage(`{"note":"Boundary check"}`)
	if _, err := save.Handler(canceled, note); err == nil {
		t.Fatal("accepted after cancel")
	}
	if _, err := save.Handler(ctx, note); err != nil {
		t.Fatal(err)
	}
	saved := trial.snapshot()
	if len(saved) != 1 || saved[0] != "Boundary check" || len(another.snapshot()) != 0 {
		t.Fatal("trial memory leak")
	}
	saved[0] = "modified"
	if trial.snapshot()[0] != "Boundary check" {
		t.Fatal("mutable snapshot")
	}
}
