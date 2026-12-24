package review

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

const checkPrompt = "runs.csv. Exclude mode=dry before grouping. Take the latest seq per app+zone. Then list all seq where state=bad. Use commas in any order."
const checkCSV = "app,zone,seq,mode,state\na,x,5,live,bad\na,x,9,live,ok\na,y,3,live,bad\na,y,7,dry,ok\nb,x,8,live,bad\nb,x,6,live,bad\n"

func finalSource(t *testing.T) (*tool.Registry, func(int, int) string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "runs.csv"), []byte(checkCSV), 0600); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	file := tool.NewReadFileTool(dir)
	if err := reg.Register(file); err != nil {
		t.Fatal(err)
	}
	return reg, func(a, b int) string {
		text, err := file.Handler(context.Background(), json.RawMessage(fmt.Sprintf(`{"path":"runs.csv","start_line":%d,"end_line":%d}`, a, b)))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
}

func checkFilePage(body string) []provider.Message {
	return evidencePair("read_file", `{"path":"runs.csv"}`, body)
}

func TestFinalCheckEditsOnlyUnsupportedMembers(t *testing.T) {
	reg, file := finalSource(t)
	msgs := checkFilePage(file(1, 7))
	for _, prompt := range []string{checkPrompt, "检查 runs.csv。先排除 mode 为 dry 的记录，取每个 app+zone 的最大 seq，再列出全部 state=bad 的 seq。顺序不限，逗号分隔。"} {
		for answer, want := range map[string]string{"5, 3, 6": "3, 8", "8": "8, 3", "7,9,99": "3, 8", "8,  3": "8,  3"} {
			c := VerifyOutcomes(context.Background(), prompt, answer, msgs, reg)
			if !c.Verified || c.Calls != 0 || c.Answer != want || c.Changed != (answer != want) {
				t.Fatalf("%s: %+v", answer, c)
			}
		}
	}
	for _, bad := range []string{checkPrompt + " Only the first 3 entries.", checkPrompt + " except app=b", checkPrompt + " in other.csv", strings.Replace(checkPrompt, "any order", "ascending order", 1), strings.Replace(checkPrompt, "app+zone", "zone+zone", 1)} {
		if c := VerifyOutcomes(context.Background(), bad, "5", msgs, reg); c.Verified || c.Calls != 0 || c.Changed {
			t.Fatal(bad, c)
		}
	}
	for _, bad := range [][]provider.Message{
		slices.Concat(msgs, evidencePair("write_file", `{}`, "ok")),
		slices.Concat(msgs, checkFilePage(strings.Replace(file(2, 2), "bad", "ok", 1))),
		checkFilePage(strings.Replace(file(1, 7), "a,y,3", "a,y,5", 1)),
		checkFilePage(strings.Replace(file(1, 7), "a,x,5", "a,x,05", 1)),
	} {
		if c := VerifyOutcomes(context.Background(), checkPrompt, "5", bad, reg); c.Verified || c.Changed {
			t.Fatal(c)
		}
	}
	if c := VerifyOutcomes(context.Background(), checkPrompt, "5 and 8", msgs, reg); c.Changed || c.Verified {
		t.Fatal(c)
	}
}

func TestFinalFillExactHolesAndLimits(t *testing.T) {
	reg, file := finalSource(t)
	msgs := slices.Concat(checkFilePage(file(1, 2)), checkFilePage(file(4, 5)), checkFilePage(file(7, 7)))
	ctx := context.Background()
	if c := VerifyOutcomes(ctx, checkPrompt, "5", msgs, nil); c.Verified || c.Changed {
		t.Fatal(c)
	}
	if c := VerifyOutcomes(ctx, checkPrompt, "5", msgs, reg); !c.Changed || c.Calls != 2 || c.Lines != 2 || c.Answer != "3, 8" {
		t.Fatal(c)
	}
	risk := tool.NewRegistry()
	def, _ := reg.Get("read_file")
	def.RiskLevel = tool.RiskSideEffect
	if err := risk.Register(def); err != nil {
		t.Fatal(err)
	}
	if c := VerifyOutcomes(ctx, checkPrompt, "5", msgs, risk); c.Calls != 0 || c.Changed {
		t.Fatal(c)
	}
	if c := VerifyOutcomes(ctx, checkPrompt, "5", checkFilePage(strings.Replace(file(1, 2), "of 7", "of 6", 1)), reg); c.Calls != 1 || c.Changed {
		t.Fatal(c)
	}
	var c OutcomeCheck
	if g := c.gaps(121, map[int]string{1: ""}); !slices.Equal(g, []lineRange{{2, 65}, {66, 121}}) {
		t.Fatal(g)
	}
	if c.gaps(122, map[int]string{1: ""}) != nil || c.gaps(8, map[int]string{1: "", 3: "", 5: "", 7: ""}) != nil {
		t.Fatal("out-of-budget gap plan")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := VerifyOutcomes(canceled, checkPrompt, "5", msgs, reg); got.Calls != 0 || got.Changed {
		t.Fatal(got)
	}
}

func TestFinalFillArtifactHeaderAndTail(t *testing.T) {
	reg, file := finalSource(t)
	store, err := tool.NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, err := store.Save("read_file", file(1, 7))
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.Register(tool.NewReadArtifactTool(store)); err != nil {
		t.Fatal(err)
	}
	head := checkFilePage(fmt.Sprintf(`[output truncated: total 8 lines, 150 bytes | saved as artifact_id="%s"]`, id))
	body, err := store.ReadLines(id, 2, 7)
	if err != nil {
		t.Fatal(err)
	}
	part := evidencePair("read_artifact", fmt.Sprintf(`{"artifact_id":"%s"}`, id), body)
	c := VerifyOutcomes(context.Background(), checkPrompt, "5", slices.Concat(head, part), reg)
	if c.Calls != 2 || c.Lines != 2 || c.Answer != "3, 8" || !c.Changed {
		t.Fatal(c)
	}
	if c = VerifyOutcomes(context.Background(), checkPrompt, "5", part, reg); c.Calls != 0 || c.Changed {
		t.Fatal("unbound artifact", c)
	}
}

func TestFinalCheckLiveLoop(t *testing.T) {
	for _, tc := range []struct {
		enabled           bool
		steps, limit, end int
		want              string
	}{
		{false, 3, 10, 7, "6"}, {true, 3, 10, 7, "3, 8"}, {true, 2, 4, 7, "3, 8"}, {true, 2, 10, 2, "3, 8"},
	} {
		reg, _ := finalSource(t)
		call := provider.ToolCall{ID: "first", Name: "read_file", Arguments: json.RawMessage(fmt.Sprintf(`{"path":"runs.csv","end_line":%d}`, tc.end))}
		p := newMockProvider("mock", "offline",
			provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{call}},
			provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "5"},
			provider.TurnResponse{StopReason: provider.StopEndTurn, Text: "6"})
		s, err := (Options{ReviewOnDemand: true, ConflictGate: "outcome-pages", VerifyOutcomes: tc.enabled}).NewSession(agent.SessionConfig{Provider: p, Registry: reg, ApprovalMode: agent.ModeReadOnly,
			SelfReviewPrompt: agent.ReviewPrompt(OutcomeEvidence),
			GuardConfig:      agent.LoopGuardConfig{MaxSteps: tc.limit}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.RunTurn(context.Background(), checkPrompt)
		history := s.History()
		s.Close()
		if err != nil || result.Answer != tc.want || history[len(history)-1].Content != tc.want || result.Steps != tc.steps || result.StoppedByGuard ||
			(result.OutcomeCheck != nil) != tc.enabled || len(p.requests) != tc.steps {
			t.Fatalf("%+v: %+v %v", tc, result, err)
		}
	}
}
