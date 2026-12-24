package review

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func evidencePair(name, args, text string) []provider.Message {
	return []provider.Message{
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "id", Name: name, Arguments: json.RawMessage(args)}}},
		{Role: provider.RoleTool, ToolResults: []provider.ToolResult{{CallID: "id", ToolName: name, Content: text}}},
	}
}

func TestEvidenceRanges(t *testing.T) {
	hint := "[rg_search truncated: first 3 matching lines/file. Resume at first omitted match and continue to EOF if needed.]\nread_file(path=\"log.txt\", start_line=5, end_line=123)\n1: record"
	args := `{"path":"log.txt","pattern":"ERROR"}`
	search := evidencePair("rg_search", args, hint)
	read := func(header string) []provider.Message { return evidencePair("read_file", `{"path":"log.txt"}`, header) }
	head := read("[file log.txt | lines 1-4 of 9]")
	mid := read("[file log.txt | lines 5-6 of 9]")
	end := read("[file log.txt | lines 7-9 of 9]")
	check := func(want bool, prompt string, events ...[]provider.Message) {
		t.Helper()
		reasons := ReviewReasons(prompt, "draft", slices.Concat(events...))
		if (len(reasons) > 0) != want || (want && !slices.Equal(reasons, []string{"unread_range"})) {
			t.Fatal(prompt, reasons)
		}
	}
	check(true, "list all", search)
	check(false, "list only the first 3", search)
	check(false, "只看前两条", search)
	check(true, "list all", search, head, end)
	check(false, "list all", search, end, mid)
	mixed := evidencePair("rg_search", `{"path":".","pattern":".*"}`, hint+"\nhead.json:1:current")
	check(false, "Verify all in head.json and log.txt", mixed, end, mid)
	check(true, "Verify all in head.json and log.txt", mixed, end)
	check(false, "list all", head, end, mid)
	check(true, "list all", head)
	check(true, "list all", search, read("[file another/log.txt | lines 1-9 of 9]"))
	check(false, "list all", search, evidencePair("rg_search", args, "1: record\n5: record"))
	check(true, "list all", search, evidencePair("rg_search", `{"path":"log.txt","pattern":"OTHER"}`, "5: OTHER"))
	check(false, "list all", read("[file log.txt | lines 1-9 of 9]\n1: "+hint))
	failed := read("[file log.txt | lines 1-9 of 9]")
	failed[1].ToolResults[0].IsError = true
	check(true, "list all", search, failed)
	preview := evidencePair("exec", "{}", "[output truncated: total 10 lines, 300 bytes | saved as artifact_id=\"art_04_abcd\"]")
	check(true, "review output", preview)
	check(true, "review output", preview, evidencePair("read_artifact", "{}", "[artifact art_04_abcd | lines 1-10 of 10]\n[note: output capped at 45 bytes]"))
	check(false, "review output", preview, evidencePair("read_artifact", "{}", "[artifact art_04_abcd | lines 1-10 of 10]"))
}

func TestMissingVerification(t *testing.T) {
	check := func(reason, prompt, answer string, sets ...[]provider.Message) {
		t.Helper()
		reasons := ReviewReasons(prompt, answer, slices.Concat(sets...))
		if (reason == "" && len(reasons) != 0) || (reason != "" && !slices.Equal(reasons, []string{reason})) {
			t.Fatal(reason, prompt, reasons)
		}
	}
	prompt := "Verify against builds.json and ci/run.csv"
	meta := evidencePair("read_file", "{}", "[file builds.json | lines 1-1 of 1]")
	check("missing_source", prompt, "v1", meta)
	check("", prompt, "v1", meta, evidencePair("rg_search", `{"path":"ci","pattern":"run"}`, "ci/run.csv:5:run"))
	check("missing_source", "请核对 ci/run.csv", "1", meta)
	check("", "outline how to inspect ci/run.csv", "No check run.")
	run := func(cmd, code string) []provider.Message {
		return evidencePair("exec", `{"command":"`+cmd+`"}`, "exit_code: "+code+"\n")
	}
	write := evidencePair("write_file", `{"path":"app.go"}`, "ok")
	ok := run("go test ./...", "0")
	build := run("go build ./...", "0")
	check("unverified_claim", "test", "tests passed", build)
	check("unverified_claim", "build", "构建成功", ok)
	check("", "verify", "Tests passed and build succeeded", ok, build)
	check("unverified_claim", "verify", "Tests passed and build succeeded", ok, build, write)
	check("unverified_claim", "test", "All tests passed")
	check("unverified_claim", "test", "Tests passed", run("echo go test", "0"))
	check("unverified_claim", "test", "Tests passed", run("pytest || true", "0"))
	check("unverified_claim", "test", "测试通过", run("pytest", "1"))
	check("unverified_claim", "test", "tests passed", ok, write)
	check("", "test", "tests passed", write, ok)
	check("", "test", "Tests did not pass", run("go test", "1"))
}

func TestDemandOnlyCurrentTurn(t *testing.T) {
	answer := func(text string) provider.TurnResponse {
		return provider.TurnResponse{Text: text, StopReason: provider.StopEndTurn}
	}
	p := newMockProvider("mock", "offline", answer("tests passed"), answer("not verified"), answer("plain"), answer("guess"), answer("unclear"))
	s, err := (Options{ReviewOnDemand: true}).NewSession(agent.SessionConfig{Provider: p})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		prompt, answer string
		steps          int
	}{{"test", "not verified", 2}, {"next", "plain", 1}, {"Verify run.csv", "unclear", 2}} {
		res, err := s.RunTurn(context.Background(), tc.prompt)
		if err != nil || res.Answer != tc.answer || res.Steps != tc.steps {
			t.Fatal(res, err)
		}
	}
	if len(p.requests) != 5 || p.requests[1].Messages[2].Content != agent.ReviewPrompt(EvidenceRule) {
		t.Fatal("review missing or repeated")
	}
}
