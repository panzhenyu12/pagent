package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func useBatch(name, raw, result string) []provider.Message {
	return []provider.Message{
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "id", Name: name, Arguments: json.RawMessage(raw)}}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "id", ToolName: name, Content: result}})}
}
func TestUsageRequiresPriorReadAndEvidence(t *testing.T) {
	read := useBatch("read_skill", `{"name":"demo"}`, "# Revision: 0123456789abcdef\n- Run package checks")
	raw := `{"command":"go test ./...","skill_use":"demo|Run package checks"}`
	check := useBatch("exec", raw, "exit_code: 0\nok")
	acts := append(read, check...)
	u := skillActivity(acts, []skill.Suggestion{{Name: "demo"}})[0]
	if !u.Suggested || !u.Complete || !u.Adopted || u.Check != "passed" || u.ReadStep != 1 || u.AdoptStep != 2 || u.Version != "0123456789abcdef" {
		t.Fatal(u)
	}
	if got := string(withoutCitation("exec", json.RawMessage(raw))); got != `{"command":"go test ./..."}` {
		t.Fatal(got)
	}
	if skillActivity(append(check, read...), nil)[0].Adopted {
		t.Fatal("retroactive adoption")
	}
	edited := append(acts, useBatch("write_file", `{"path":"new"}`, "ok")...)
	if skillActivity(edited, nil)[0].Check != "stale" {
		t.Fatal("outdated check")
	}
	failed := append(edited, useBatch("exec", `{"command":"go test ./..."}`, "exit_code: 1")...)
	narrow := useBatch("exec", strings.Replace(raw, "./...", "./small", 1), "exit_code: 0")
	if skillActivity(append(failed, narrow...), nil)[0].Check != "failed" {
		t.Fatal("narrow check hid failure")
	}
	if skillActivity(append(failed, check...), nil)[0].Check != "passed" {
		t.Fatal("rerun did not clear failure")
	}
	for _, msg := range [][]provider.Message{
		useBatch("exec", strings.Replace(raw, "package", "another", 1), "exit_code: 0"),
		useBatch("exec", `{"command":"go test ./..."}`, "exit_code: 0"),
	} {
		if skillActivity(append(read, msg...), nil)[0].Adopted {
			t.Fatal("invented attribution")
		}
	}
	same := useBatch("read_skill", `{"name":"demo"}`, "Run package checks")
	call, r := check[0].ToolCalls[0], check[1].ToolResults[0]
	call.ID = "second"
	r.CallID = "second"
	same[0].ToolCalls = append(same[0].ToolCalls, call)
	same[1].ToolResults = append(same[1].ToolResults, r)
	if skillActivity(same, nil)[0].Adopted {
		t.Fatal("same batch adoption")
	}
}

func TestSkillPageCoverageAndPrivateReplay(t *testing.T) {
	msgs := useBatch("read_skill", `{"name":"demo"}`, "[output truncated: total 6 lines, 500 bytes | saved as artifact_id=\"a\"]\n--- HEAD PREVIEW ---\nfirst\nx\n\n--- TAIL PREVIEW ---\ny\nlast")
	page := func(text string) []provider.Message { return useBatch("read_artifact", `{"artifact_id":"a"}`, text) }
	msgs = append(msgs, page("[artifact a | lines 2-5 of 6]\n2: aaa\n3: bbb\n4: abc ...[line truncated]\n[note: output capped at 25 bytes; narrow line range to inspect more]\n")...)
	u := skillActivity(msgs, nil)[0]
	if !u.Truncated || !u.Revisited || u.Complete {
		t.Fatal(u)
	}
	msgs = append(msgs, page("[artifact b | lines 4-5 of 6]\n4: next\n5: other\n")...)
	if skillActivity(msgs, nil)[0].Complete {
		t.Fatal("unrelated artifact")
	}
	msgs = append(msgs, page("[artifact a | lines 4-5 of 6]\n4: next\n5: other\n")...)
	u = skillActivity(msgs, nil)[0]
	if !u.Complete {
		t.Fatal(u)
	}
	var events []SessionEvent
	for i := range msgs {
		events = append(events, SessionEvent{Type: EventMessage, Message: &msgs[i]})
	}
	events = append(events, SessionEvent{Type: EventTurn, Turn: &TurnTrace{}})
	var old, live TraceStats
	old.AddSession(events)
	events[len(events)-1].Turn.Skills = []skill.Use{u}
	live.AddSession(events)
	if !reflect.DeepEqual(old.Skills, live.Skills) || live.Skills.Complete != 1 {
		t.Fatal(old.Skills, live.Skills)
	}
	data, _ := json.Marshal(old)
	if strings.Contains(string(data), "demo") {
		t.Fatal("private skill name leaked")
	}
}

func TestSkillRevisionIsolation(t *testing.T) {
	msgs := useBatch("read_skill", `{"name":"demo"}`, "# Revision: 0123456789abcdef\nRun first check")
	msgs = append(msgs, useBatch("read_skill", `{"name":"demo"}`, "# Revision: fedcba9876543210\nRun new check\n# Revision: 0123456789abcdef")...)
	msgs = append(msgs, useBatch("exec", `{"command":"go test ./...","skill_use":"demo|Run first check"}`, "exit_code: 0")...)
	if u := skillActivity(msgs, nil)[0]; u.Adopted || u.Version != "fedcba9876543210" || u.ReadStep != 2 {
		t.Fatal(u)
	}
}

func TestLiveRecallAfterFailureAndCitedAction(t *testing.T) {
	reg := tool.NewRegistry()
	for _, def := range []tool.ToolDef{
		{Name: "read_skill", Handler: func(context.Context, json.RawMessage) (string, error) {
			return "# Revision: 0123456789abcdef\nCheck current package.", nil
		}},
		{Name: "exec", Handler: func(_ context.Context, args json.RawMessage) (string, error) {
			if strings.Contains(string(args), "skill_use") {
				t.Error("citation reached handler")
			}
			if strings.Contains(string(args), "inspect") {
				return "exit_code: 1\nmissing dependency", nil
			}
			return "exit_code: 0\nok", nil
		}},
	} {
		def.RiskLevel = tool.RiskReadOnly
		def.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		if err := reg.Register(def); err != nil {
			t.Fatal(err)
		}
	}
	call := func(id, name, raw string) provider.TurnResponse {
		return provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{ID: id, Name: name, Arguments: json.RawMessage(raw)}}}
	}
	p := newMockProvider("mock", "fixture", call("a", "exec", `{"command":"inspect"}`), call("b", "read_skill", `{"name":"demo"}`), call("c", "exec", `{"command":"go test ./...","skill_use":"demo|Check current package"}`), provider.TurnResponse{Text: "done", StopReason: provider.StopEndTurn})
	s, err := NewSession(SessionConfig{Registry: reg, Provider: p, RecallSkills: func(q string) []skill.Suggestion {
		if !strings.Contains(q, "missing dependency") {
			return nil
		}
		return []skill.Suggestion{{Name: "demo", Version: "0123456789abcdef"}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	turn, err := s.RunTurn(t.Context(), "investigate")
	if err != nil || len(turn.Skills) != 1 {
		t.Fatal(turn, err)
	}
	u := turn.Skills[0]
	if !u.Suggested || u.SuggestionSource != "tool_error" || !u.Adopted || u.Check != "passed" || u.AdoptStep != 3 {
		t.Fatal(u)
	}
	snap := s.LearningSnapshot()
	if !snap.Synthetic[3] || snap.LastTurn != 0 || !reflect.DeepEqual(snap.Request.Tools, p.requests[0].Tools) {
		t.Fatal("prompt or origin drift")
	}
	if !strings.Contains(string(snap.Request.Tools[1].InputSchema), "skill_use") || strings.Contains(string(reg.Specs()[1].InputSchema), "skill_use") {
		t.Fatal("citation schema scope")
	}
}

func TestMCPCitationBoundary(t *testing.T) {
	for _, native := range []bool{false, true} {
		name := "mcp__fixture__lookup"
		schema := `{"type":"object","properties":{"name":{"type":"integer"}}}`
		if native {
			schema = `{"type":"object","properties":{"skill_use":{"type":"string"}}}`
		}
		reg := tool.NewRegistry()
		if err := reg.Register(tool.ToolDef{Name: "read_skill", RiskLevel: tool.RiskReadOnly, InputSchema: json.RawMessage(`{"type":"object"}`), Handler: func(context.Context, json.RawMessage) (string, error) {
			return "# Revision: 0123456789abcdef\nCompare timestamps.", nil
		}}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(tool.ToolDef{Name: name, RiskLevel: tool.RiskReadOnly, InputSchema: json.RawMessage(schema), Handler: func(_ context.Context, raw json.RawMessage) (string, error) {
			if native != strings.Contains(string(raw), "skill_use") || !strings.Contains(string(raw), "9007199254740993") {
				t.Error("wrong MCP arguments", string(raw))
			}
			return "ok", nil
		}}); err != nil {
			t.Fatal(err)
		}
		p := newMockProvider("mock", "fixture",
			provider.TurnResponse{ToolCalls: []provider.ToolCall{{ID: "1", Name: "read_skill", Arguments: json.RawMessage(`{"name":"demo"}`)}}, StopReason: provider.StopToolUse},
			provider.TurnResponse{ToolCalls: []provider.ToolCall{{ID: "2", Name: name, Arguments: json.RawMessage(`{"name":9007199254740993,"skill_use":"demo|Compare timestamps"}`)}}, StopReason: provider.StopToolUse},
			provider.TurnResponse{Text: "ok", StopReason: provider.StopEndTurn})
		s, err := NewSession(SessionConfig{Registry: reg, Provider: p, RecallSkills: func(string) []skill.Suggestion { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := s.RunTurn(t.Context(), "test")
		s.Close()
		if err != nil || len(turn.Skills) != 1 || turn.Skills[0].Adopted == native {
			t.Fatal(err, turn.Skills)
		}
		trail := TraceSkills(s.History(), p.requests[0].Tools...)
		if len(trail.Reads) != 1 || (trail.Reads[0].CitedActions > 0) == native {
			t.Fatal("MCP field mistaken for Skill citation during review")
		}
		if strings.Contains(string(p.requests[0].Tools[1].InputSchema), "exact quote") == native {
			t.Fatal("schema conflict")
		}
	}
}

func TestTrailUsesOnlyPreviouslyDeliveredPages(t *testing.T) {
	read := useBatch("read_skill", `{"name":"demo"}`, "[output truncated: total 5 lines, 500 bytes | saved as artifact_id=\"a\"]\n--- HEAD PREVIEW ---\n# Revision: 0123456789abcdef\nfirst\n\n--- TAIL PREVIEW ---\nlast")
	action := useBatch("exec", `{"command":"inspect-delivery","skill_use":"demo|private citation"}`, "exit_code: 0\nok")
	page := useBatch("read_artifact", `{"artifact_id":"a"}`, "[artifact a | lines 3-4 of 5]\n3: inspect-delivery\n4: other step\n")
	msgs := append(read, action...)
	msgs = append(msgs, page...)
	msgs = append(msgs, action...)
	tr := TraceSkills(msgs)
	if len(tr.Reads) != 1 || len(tr.Actions) != 2 {
		t.Fatal("missing evidence")
	}
	u := tr.Reads[0]
	if tr.Actions[0].Saw(u, "inspect-delivery") || !tr.Actions[1].Saw(u, "inspect-delivery") || strings.Contains(tr.Actions[1].Arguments, "citation") {
		t.Fatal("wrong page or citation leaked")
	}
	u.Version = "fedcba9876543210"
	if tr.Actions[1].AfterRead(u) {
		t.Fatal("cross-version match")
	}
	// Reading and acting in the same parallel batch cannot establish use.
	read[0].ToolCalls = append(read[0].ToolCalls, provider.ToolCall{ID: "other", Name: "exec", Arguments: json.RawMessage(`{}`)})
	read[1].ToolResults = append(read[1].ToolResults, provider.ToolResult{CallID: "other", ToolName: "exec", Content: "ok"})
	if len(TraceSkills(read).Actions) != 0 {
		t.Fatal("accepted same-batch read")
	}
}

func TestCitedExitDoesNotRequireKnownCommand(t *testing.T) {
	h := useBatch("read_skill", `{"name":"demo"}`, "# Revision: 0123456789abcdef\n- Inspect the collection")
	h = append(h, useBatch("exec", `{"command":"catalogue --compare","skill_use":"demo|Inspect the collection"}`, "exit_code: 0")...)
	h = append(h, useBatch("exec", `{"command":"pwd"}`, "exit_code: 0")...)
	if got := skillActivity(h, nil)[0]; !got.Adopted || got.Check != "passed" {
		t.Fatal(got)
	}
}

func TestCitationCountsAndPairing(t *testing.T) {
	read := useBatch("read_skill", `{"name":"demo"}`, "# Revision: 0123456789abcdef\n- Compare timestamps.")
	call := useBatch("mcp__check", `{"id":1,"skill_use":"demo|Compare timestamps"}`, "verified")
	bad := useBatch("mcp__check", `{"id":2,"skill_use":"demo|Compare amounts"}`, "verified")
	h := append(read, call...)
	h = append(h, call...)
	h = append(h, bad...)
	tr := TraceSkills(h)
	u := tr.Reads[0]
	if !u.Adopted || u.CitedActions != 2 || u.UnmatchedCitations != 1 || tr.Actions[0].CitedMethod(u) != "- Compare timestamps." || tr.Actions[2].CitedMethod(u) != "" {
		t.Fatal(u)
	}
	call[1].ToolResults = append(call[1].ToolResults, call[1].ToolResults[0])
	if u := skillActivity(append(read, call...), nil)[0]; u.Adopted || u.CitedActions != 0 {
		t.Fatal("unpaired citation", u)
	}
}

func TestIndexVisibilityIsSeparateFromSuggestionAndRead(t *testing.T) {
	store, id, err := NewDailyStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	cat := skill.NewCatalog([]skill.Skill{{Name: "second"}, {Name: "first"}})
	p := newMockProvider("mock", "model", provider.TurnResponse{Text: "done", StopReason: provider.StopEndTurn})
	s, err := NewSession(SessionConfig{ID: id, Store: store, Provider: p, Registry: tool.NewRegistry(), SkillNames: cat.Names,
		SystemPrompt: skill.FormatPromptSection(cat.List()), RecallSkills: func(string) []skill.Suggestion { return []skill.Suggestion{{Name: "second"}} }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.RunTurn(t.Context(), "check"); err != nil {
		t.Fatal(err)
	}
	ev, err := LoadAllSessionEvents(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	turn := ev[len(ev)-1].Turn
	if turn == nil || !reflect.DeepEqual(turn.VisibleSkills, []string{"first", "second"}) || len(turn.Skills) != 1 || turn.Skills[0].SuggestionSource != "request" || turn.Skills[0].Read {
		t.Fatal(turn)
	}
}
