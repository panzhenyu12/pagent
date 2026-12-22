package rsi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestReplayArtifactOnlyAliasesIdenticalPreview(t *testing.T) {
	store, err := tool.NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	arg := json.RawMessage(`{"path":"data"}`)
	cfg := tool.OutputGuardConfig{MaxLines: 1}
	text := "header\nrow\n"
	def := tool.ToolDef{Name: "read_file", Handler: func(context.Context, json.RawMessage) (string, error) { return text, nil }}
	out, err := tool.WrapWithOutputGuard(store, cfg, def.Name, def.Handler)(t.Context(), arg)
	if err != nil {
		t.Fatal(err)
	}
	recorded := "art_777_abcdef"
	expected := strings.Replace(out, reviewHandle.FindStringSubmatch(out)[1], recorded, 2)
	r := &draftReplay{batchCalls: []provider.ToolCall{{ID: "1", Name: def.Name, Arguments: arg}}, expected: []provider.ToolResult{{CallID: "1", ToolName: def.Name, Content: expected}}}
	h := r.guardReplay(def, store, cfg).Handler
	text = "header\nbad\n"
	if got, _ := h(t.Context(), arg); got == expected {
		t.Fatal("accepted changed preview")
	}
	if _, err = store.ReadLines(recorded, 1, 2); err == nil {
		t.Fatal("bound changed result")
	}
	text = "header\nrow\n"
	if got, err := h(t.Context(), arg); err != nil || got != expected {
		t.Fatal(err, got)
	}
	body, err := store.ReadLines(recorded, 1, 2)
	if err != nil || !strings.Contains(body, "2: row") || !strings.Contains(body, recorded) {
		t.Fatal(body, err)
	}
	if store.BindReplayID("missing", "foo") {
		t.Fatal("bound missing output")
	}
	r.started = true
	if got, _ := h(t.Context(), arg); got == expected {
		t.Fatal("replayed live review")
	}
}

func TestOutcomesGateIsIndependent(t *testing.T) {
	good := `[{"name":"generic"},{"name":"scope","rule":"Check retry scope.","on_demand":true,"conflicts_only":true,"check_outcomes":true}]`
	rules, err := reviewRules([]byte(good))
	if err != nil || rules[1].gate() != "outcomes" {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(good, `"conflicts_only":true`, `"conflicts_only":false`, 1), strings.Replace(good, `"check_outcomes"`, `"check_contract":true,"check_outcomes"`, 1)} {
		if _, err := reviewRules([]byte(bad)); err == nil {
			t.Fatal("bad gate")
		}
	}
}
