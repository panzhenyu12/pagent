package review

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestDevEvidenceRequiresCurrentFullCheck(t *testing.T) {
	prompt := "Update files: a.go, b.go\nVerify: go test ./..."
	a := evidencePair("write_file", `{"path":"a.go"}`, "ok")
	b := evidencePair("write_file", `{"path":"./b.go"}`, "ok")
	red := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 1\n")
	green := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 0\n")
	local := evidencePair("exec", `{"command":"go test ./pkg"}`, "exit_code: 0\n")
	wrongDir := evidencePair("exec", `{"command":"go test ./...","workdir":"sub"}`, "exit_code: 0\n")
	failed := DevelopmentEvidence(prompt, slices.Concat(a, red, local, wrongDir))
	if !failed.Missing || !failed.Failed || !failed.Narrow || failed.Verified || failed.Advice() == "" {
		t.Fatal(failed)
	}
	edited := slices.Concat(a, green, b)
	stale := DevelopmentEvidence(prompt, edited)
	if stale.Missing || !stale.Stale || stale.Verified || stale.Advice() == "" {
		t.Fatal(stale)
	}
	for _, q := range []string{prompt, "修改文件：a.go，b.go\n验证命令：\x60go test ./...\x60"} {
		if e := DevelopmentEvidence(q, slices.Concat(edited, green)); e.Advice() != "" || !e.Verified || e.Stale {
			t.Fatal(e)
		}
		if !unsupportedDevPass(q, "PASS", edited) || unsupportedDevPass(q, "PASS", slices.Concat(edited, green)) || unsupportedDevPass(q, "Tests did not pass", edited) {
			t.Fatal("wrong pass handling")
		}
	}
	for _, q := range []string{"explain go test ./...", prompt + "\nVerify: npm test", prompt + " && echo success", "Verify: echo done"} {
		if e := DevelopmentEvidence(q, red); e.Required || e.Advice() != "" {
			t.Fatal(e)
		}
	}
	opaque := evidencePair("exec", `{"command":"go test ./... && edit"}`, "exit_code: 0\n")
	if !unsupportedDevPass(prompt, "PASS\n\nSuccess", slices.Concat(edited, green, opaque)) {
		t.Fatal("opaque shell change kept stale evidence")
	}
	green[1].ToolResults[0].IsError = true
	if DevelopmentEvidence(prompt, slices.Concat(a, b, green)).Verified {
		t.Fatal("errored check accepted")
	}
}

func TestDevParallelEditInvalidates(t *testing.T) {
	w := provider.ToolCall{ID: "write", Name: "write_file", Arguments: json.RawMessage(`{"path":"a.go"}`)}
	c := provider.ToolCall{ID: "check", Name: "exec", Arguments: json.RawMessage(`{"command":"go test ./..."}`)}
	r := []provider.ToolResult{{CallID: "write", ToolName: "write_file"}, {CallID: "check", ToolName: "exec", Content: "exit_code: 0\n"}}
	for i := 0; i < 2; i++ {
		msgs := []provider.Message{{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{w, c}}, provider.NewToolResultsMessage(r)}
		if e := DevelopmentEvidence("Verify: go test ./...", msgs); !e.Stale || e.Verified {
			t.Fatal(e)
		}
		slices.Reverse(r)
	}
}

func TestDevRepairPreservesPermissionAndStops(t *testing.T) {
	reg := tool.NewRegistry()
	writes := 0
	def := tool.NewWriteFileTool(t.TempDir())
	def.Handler = func(context.Context, json.RawMessage) (string, error) { writes++; return "saved", nil }
	if err := reg.Register(def); err != nil {
		t.Fatal(err)
	}
	p := newMockProvider("mock", "offline",
		provider.TurnResponse{Text: "PASS", StopReason: provider.StopEndTurn},
		provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{Name: "write_file", ID: "edit", Arguments: json.RawMessage(`{"path":"a.go"}`)}}},
		provider.TurnResponse{Text: "PASS", StopReason: provider.StopEndTurn})
	s, err := (Options{ReviewDevelopment: true}).NewSession(agent.SessionConfig{Provider: p, Registry: reg, ApprovalMode: agent.ModeReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.RunTurn(context.Background(), "Update files: a.go\nVerify: go test ./...")
	if err != nil || r.Answer != devUnverified || writes != 0 || len(p.requests) != 3 || s.ApprovalMode() != agent.ModeReadOnly {
		t.Fatal(r, err, writes)
	}
	if !strings.Contains(p.requests[1].Messages[2].Content, "required file") {
		t.Fatal("missing advice")
	}
	if _, err = (Options{ReviewOnDemand: true, ReviewDevelopment: true}).NewSession(agent.SessionConfig{Provider: p}); err == nil {
		t.Fatal("overlapping reviews")
	}
}
