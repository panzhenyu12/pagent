package curation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type event = agent.SessionEvent

func msg(m provider.Message) event { return event{Type: agent.EventMessage, Message: &m} }
func user(s string) event {
	e := msg(provider.NewUserMessage(s))
	e.Origin = agent.OriginUser
	return e
}
func answer(s string) event { return msg(provider.Message{Role: provider.RoleAssistant, Content: s}) }
func end(seq uint64) event  { return event{Type: agent.EventTurn, Turn: &agent.TurnTrace{Seq: seq}} }
func tool(id, name, args string) provider.ToolCall {
	return provider.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(args)}
}
func action(calls ...provider.ToolCall) event {
	return msg(provider.Message{Role: provider.RoleAssistant, ToolCalls: calls})
}
func result(id, text string, failed bool) provider.ToolResult {
	return provider.ToolResult{CallID: id, Content: text, IsError: failed}
}
func results(rr ...provider.ToolResult) event { return msg(provider.NewToolResultsMessage(rr)) }
func run(t *testing.T, o Options, es ...event) (string, Stats) {
	t.Helper()
	var b bytes.Buffer
	x, err := NewExporter(o, &b)
	if err != nil {
		t.Fatal(err)
	}
	if err = x.session(t.Context(), "session", es, nil); err != nil {
		t.Fatal(err)
	}
	return b.String(), x.Stats()
}

func TestSidecarAppendOnly(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	hash, _ := WorkspaceHash(work)
	ref := agent.ReferenceTurn([]event{user("private task"), answer("private answer"), end(7)})
	path := filepath.Join(root, ".curation", hash, "session.jsonl")
	add := func() {
		if err := Append(root, work, "session", ref, Negative, "demo", "v2", "stale", "private note"); err != nil {
			t.Error(err)
		}
	}
	add()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(add)
	}
	wg.Wait()
	all, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(all, before) || bytes.Contains(all, []byte("private")) {
		t.Fatal("sidecar changed or leaked text", err)
	}
	labels, err := Load(root, hash, "session")
	if err != nil || len(labels) != 9 || labels[0].MsgCount != 2 || labels[0].TurnStart != 7 || labels[0].TurnEnd != 7 || labels[0].NoteHash == "" || labels[0].Digest != ref.Digest {
		t.Fatal("bad references", err)
	}
	for i, p := range []string{path, filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		want := os.FileMode(0700)
		if i == 0 {
			want = 0600
		}
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
			t.Fatal("unsafe permissions")
		}
	}
	if err = Append(root, work, "../bad", ref, Positive, "demo", "v1", "", ""); err == nil {
		t.Fatal("unsafe id")
	}
	if err = os.Symlink(path, filepath.Join(filepath.Dir(path), "link.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err = Append(root, work, "link", ref, Positive, "demo", "v1", "", ""); err == nil {
		t.Fatal("followed symlink")
	}
	if _, err = Load(root, hash, "link"); err == nil {
		t.Fatal("read symlink")
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = Load(root, hash, "session"); err == nil {
		t.Fatal("public sidecar")
	}
}

func TestCleanChatML(t *testing.T) {
	o := Options{Format: "sft", Strip: true, KeepReasoning: true}
	inject := user("injected")
	inject.Origin = agent.OriginHook
	inject.OriginSubtype = agent.SubtypeSkillRecall
	cont := user("continuation")
	cont.Origin = agent.OriginSynthetic
	cont.OriginSubtype = agent.SubtypeContinuation
	a := action(tool("example", "read_case", `{}`), tool("read", "read_skill", `{}`), tool("a", "exec", `{"skill_use":"demo|citation","n":9007199254740993}`), tool("b", "read_file", `{}`))
	a.Message.ProviderMeta = &provider.ProviderMeta{ReasoningContent: "prepare", Model: "fixture", ResponseID: "hidden"}
	rr := results(result("example", "private case content", false), result("b", "second", false), result("read", "scaffolding", false), result("a", "exit_code: 0\nfirst", false))
	es := []event{user("request"), inject, a, rr, answer("ans"), cont, answer("wer"), end(1)}
	raw, s := run(t, o, es...)
	if s.Exported != 1 || s.AvgMessages != 5 || s.AvgChars <= 0 {
		t.Fatal(raw, s)
	}
	for _, noise := range []string{"hidden", "injected", "read_case", "private case content", "read_skill", "skill_use", "citation", "scaffolding", "continuation"} {
		if strings.Contains(raw, noise) {
			t.Fatal(noise, raw)
		}
	}
	var row sftRow
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatal(err)
	}
	m := row.Messages
	if len(m[1].Calls) != 2 || m[1].Content != "<think>\nprepare\n</think>\n" || m[1].Calls[0].Function.Arguments != `{"n":9007199254740993}` || m[2].CallID != "a" || m[3].CallID != "b" || m[4].Content != "answer" || row.Meta.Model != "fixture" {
		t.Fatal(raw)
	}
	o.ReasoningFormat = "field"
	o.PureChatML = true
	if raw, _ = run(t, o, es...); !strings.Contains(raw, `"reasoning":"prepare"`) || strings.Contains(raw, `"meta"`) {
		t.Fatal(raw)
	}
	o.KeepReasoning = false
	o.Strip = false
	if raw, _ = run(t, o, es...); strings.Contains(raw, "prepare") || !strings.Contains(raw, "read_skill") || !strings.Contains(raw, "skill_use") {
		t.Fatal(raw)
	}
	for _, bad := range []event{results(result("read", "", false)), results(result("a", "", false), result("a", "", false), result("b", "", false)), results(result("read", "", false), result("b", "", false), result("x", "", false))} {
		if _, s = run(t, o, user("task"), a, bad, answer("ok"), end(2)); s.Unpaired != 1 || s.Exported != 0 {
			t.Fatal(s)
		}
	}
}

func TestTerminalStatesAndSecrets(t *testing.T) {
	o := Options{Format: "sft", Strip: true, KeepReasoning: true}
	for _, tt := range []agent.TurnTrace{{StoppedByGuard: true}, {Truncated: true}, {StopReason: "canceled"}, {Error: "error"}} {
		if _, s := run(t, o, user("go"), answer("no"), event{Type: agent.EventTurn, Turn: &tt}); s.Incomplete != 1 || s.Exported != 0 {
			t.Fatal(s)
		}
	}
	hidden := answer("ok")
	hidden.Message.ProviderMeta = &provider.ProviderMeta{ReasoningContent: "Bearer " + strings.Repeat("a", 22)}
	for _, m := range []event{answer("sk-" + strings.Repeat("b", 32)), hidden, action(tool("t", "exec", `{"password":"test-value"}`)), answer(`{"api_key":"01234567890123456789"}`)} {
		if raw, s := run(t, o, user("task"), m, end(3)); s.Secret != 1 || raw != "" {
			t.Fatal("leak or wrong statistic", s)
		}
	}
	es := []event{user("one"), answer("ok"), end(1), {Type: agent.EventCompaction, Summary: "noise"}, {Type: agent.EventSnapshot, Snapshot: []provider.Message{provider.NewUserMessage("noise")}}, user("two"), answer("ok"), end(2), user("broken"), {Type: agent.EventReset}, answer("noise"), end(3), user("three"), answer("ok"), end(4), user("dangling")}
	raw, s := run(t, o, es...)
	if strings.Contains(raw, "noise") || s.Exported != 3 || s.Incomplete != 2 {
		t.Fatal(raw, s)
	}
}

func TestStepPairs(t *testing.T) {
	for _, tc := range []struct {
		outcome      agent.ToolResultOrigin
		body, source string
	}{
		{agent.ToolResultDeniedUser, "denied", hitl}, {agent.ToolResultExecuted, "no such file", retry}, {agent.ToolResultExecuted, `{"error":"timeout"}`, ""}, {agent.ToolResultBlocked, "blocked", ""}, {agent.ToolResultDeniedAI, "denied", ""}, {agent.ToolResultDeniedReadOnly, "denied", ""},
	} {
		bad := results(result("bad", tc.body, true))
		bad.ToolResults = []agent.TraceToolResult{{CallID: "bad", Outcome: tc.outcome, Reason: "private correction"}}
		good := results(result("good", "exit_code: 0\nsuccess", false))
		good.ToolResults = []agent.TraceToolResult{{CallID: "good", Outcome: agent.ToolResultExecuted}}
		es := []event{user("task"), action(tool("bad", "exec", `{"command":"before"}`)), bad, action(tool("good", "exec", `{"command":"after"}`)), good, answer("ok"), end(1)}
		o := Options{Format: "dpo", Strip: true}
		raw, s := run(t, o, es...)
		if tc.source == "" {
			if raw != "" || s.Unpaired != 1 {
				t.Fatal(s)
			}
			continue
		}
		var row dpoRow
		if err := json.Unmarshal([]byte(raw), &row); err != nil || s.Sources[tc.source] != 1 || s.Exported != 1 || len(row.Prompt) != 1 || row.Meta.Source != tc.source || row.Chosen.Calls[0].ID != "good" || row.Rejected.Calls[0].ID != "bad" || strings.Contains(raw, "private correction") {
			t.Fatal(s, err, raw)
		}
		es[4].Message.ToolResults[0].IsError = true
		if raw, s = run(t, o, es...); raw != "" || s.Incomplete != 1 {
			t.Fatal(s)
		}
	}
}

func TestCrossToolFixAndBoundaries(t *testing.T) {
	es := []event{user("inspect"), action(tool("bad", "edit_file", `{"path":"x"}`)), results(result("bad", "not found", true)), action(tool("ok", "write_file", `{"path":"x"}`)), results(result("ok", "written", false)), answer("ok"), end(1)}
	o := Options{Format: "dpo", Strip: true, TRL: true}
	raw, s := run(t, o, es...)
	if s.Exported != 1 || !strings.Contains(raw, `"chosen":[{`) || !strings.Contains(raw, `"rejected":[{`) {
		t.Fatal(s, raw)
	}
	es[3] = action(tool("ok", "write_file", `{"path":"other"}`))
	if raw, _ = run(t, o, es...); raw != "" {
		t.Fatal("paired unrelated action")
	}
	es[3] = action(tool("ok", "edit_file", `{"path":"different"}`))
	for _, kind := range []agent.EventType{agent.EventReset, agent.EventCompaction} {
		split := append(append([]event{}, es[:3]...), event{Type: kind}, user("next"))
		if raw, _ = run(t, o, append(split, es[3:]...)...); raw != "" {
			t.Fatal("crossed segment")
		}
	}
}

func TestSkillPagingRemovesOnlySkillResults(t *testing.T) {
	o := Options{Format: "sft", Strip: true}
	raw, s := run(t, o, user("task"), action(tool("a", "read_skill", `{}`)), results(result("a", `[output truncated: total 50 lines, 123 bytes | saved as artifact_id="secret-page"]`, false)),
		action(tool("page", "read_artifact", `{"artifact_id":"secret-page"}`), tool("other", "read_artifact", `{"artifact_id":"normal"}`)), results(result("other", "ordinary result", false), result("page", "private skill text", false)), answer("done"), end(1))
	if s.Exported != 1 || s.AvgMessages != 4 || strings.Contains(raw, "secret-page") || strings.Contains(raw, "private skill") || !strings.Contains(raw, "ordinary result") {
		t.Fatal(raw, s)
	}
}

func TestEvidenceReviewExportsOnlyFinalAnswer(t *testing.T) {
	anchor := user("scope")
	anchor.Origin, anchor.OriginSubtype = agent.OriginHook, agent.SubtypeBeforeModel
	review := user("audit")
	review.Origin, review.OriginSubtype = agent.OriginHook, agent.SubtypeBeforeComplete
	raw, s := run(t, Options{Format: "sft", Strip: true}, anchor, user("question"), answer("draft"), review, answer("corrected"), end(1))
	if s.Exported != 1 || s.AvgMessages != 2 || !strings.Contains(raw, "corrected") || strings.Contains(raw, "draft") || strings.Contains(raw, "audit") || strings.Contains(raw, "scope") {
		t.Fatal(s, raw)
	}
}

func TestDPONonzeroExitCannotBeARecovery(t *testing.T) {
	bad := results(result("bad", "denied", true))
	bad.ToolResults = []agent.TraceToolResult{{CallID: "bad", Outcome: agent.ToolResultDeniedUser}}
	for _, code := range []string{"1", "0"} {
		good := results(result("good", "[output truncated: large]\n--- HEAD PREVIEW ---\nexit_code: "+code+"\nreport", false))
		good.ToolResults = []agent.TraceToolResult{{CallID: "good", Outcome: agent.ToolResultExecuted}}
		_, s := run(t, Options{Format: "dpo", Strip: true}, user("task"), action(tool("bad", "exec", `{"command":"before"}`)), bad, action(tool("good", "exec", `{"command":"after"}`)), good, answer("ok"), end(1))
		if (s.Exported == 1) != (code == "0") {
			t.Fatal(code, s)
		}
	}
}
