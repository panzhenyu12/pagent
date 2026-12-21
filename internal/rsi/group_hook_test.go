package rsi

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestGroupedTemplate(t *testing.T) {
	p := goodProposal()
	if _, _, err := renderEdit(p, "", groupHook); err == nil {
		t.Fatal("allowed a prompt in a hook experiment")
	}
	p.Component = "control_flow"
	p.Rule = `For grouped sums, reconcile "count" against independent totals.`
	path, src, err := renderEdit(p, "", groupHook)
	if err != nil || path != hookDir+"/pipeline.go" || len(lintGo(path, src)) != 0 {
		t.Fatal(path, err, lintGo(path, src))
	}
	test := `package hooks
 import("context";"testing")
 func TestTrigger(t *testing.T){
 p:=NewPipeline()
 for _,tc:=range []struct{prompt string; first,disabled,want bool}{
 {"按部门分组，统计金额总和",true,false,true},
 {"SUM balances per group",true,false,true},
 {"group by year and give totals",true,false,true},
 {"Create a grouped summary",true,false,false},
 {"return the sum",true,false,false},
 {"按类别分组",true,false,false},
 {"每组合计",false,false,false},
 {"每组合计",true,true,false},
 }{
  got:=p.BeforeModelCall(context.Background(), ModelCallView{TurnStart:tc.first,DisableToolUse:tc.disabled,UserInput:tc.prompt})
  if (got.AppendUserNotes!="")!=tc.want{t.Fatal(tc)}
 }
 if p.BeforeComplete(context.Background(), CompleteView{}).BouncePrompt!=""{t.Fatal("unexpected bounce")}
 }`
	compileHookTest(t, src, test)
}

func compileHookTest(t *testing.T, src []byte, test string) {
	t.Helper()
	// Compile the actual rendered candidate with the frozen contract, independently
	// of the kernel's normally inert hook implementation.
	dir := t.TempDir()
	contract, err := os.ReadFile("../harness/hooks/contract.go")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"go.mod": []byte("module offline.test/hooks\n\ngo 1.22\n"), "contract.go": contract, "pipeline.go": src, "pipeline_test.go": []byte(test)} {
		if err = os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command("go", "test", "-count=1", ".")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}

func TestGroupedTraceProof(t *testing.T) {
	const rule = "Check group sums."
	start := func(text string) agent.SessionEvent {
		msg := provider.NewUserMessage(text)
		return agent.SessionEvent{Type: agent.EventMessage, Origin: agent.OriginUser, Message: &msg}
	}
	note := start(rule)
	note.Origin = agent.OriginHook
	note.OriginSubtype = agent.SubtypeBeforeModel
	step := agent.SessionEvent{Type: agent.EventStep, Step: &agent.StepTrace{}}
	makeTrace := func(events ...agent.SessionEvent) TrialResult {
		f, err := os.CreateTemp(t.TempDir(), "trial")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		enc := json.NewEncoder(f)
		for _, e := range events {
			if err := enc.Encode(e); err != nil {
				t.Fatal(err)
			}
		}
		return TrialResult{TracePath: f.Name(), Validity: ValidityOK}
	}
	group, other := start("Compute the sum per group"), start("Summarize events")
	good := makeTrace(group, note, step)
	if n, err := verifyGroupHook([]TrialResult{good, makeTrace(other, step)}, rule); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for _, bad := range []TrialResult{makeTrace(group, step), makeTrace(other, note, step), makeTrace(group, step, note), makeTrace(group, note, note, step)} {
		if _, err := verifyGroupHook([]TrialResult{good, bad}, rule); err == nil {
			t.Fatal("unverified activation")
		}
	}
	if _, err := verifyGroupHook([]TrialResult{good}, "different"); err == nil {
		t.Fatal("unreviewed note")
	}
	if _, err := verifyGroupHook([]TrialResult{makeTrace(other, step)}, rule); err == nil {
		t.Fatal("no exposure")
	}
}

func TestGroupedDesign(t *testing.T) {
	p := goodProposal()
	p.Predicted = []string{"T02"}
	p.Component = "control_flow"
	payload, _ := json.Marshal(p)
	m := &mentorStub{t: t, answers: []string{
		`{"cluster":"sum","failure_modes":"missing","success_habits":"count","efficiency":"short"}`,
		string(payload),
		`{"verdict":"accept","violations":[],"rationale":"conditional"}`,
	}}
	r := newTestRound(t, m)
	r.opt.Hook = groupHook
	r.inc = t.TempDir()
	setupProposalTree(t, r)
	_, ids, _, err := r.design(context.Background(), []digest{{Alias: "T01"}, {Alias: "T02", GroupTarget: true}}, []TrialResult{{TaskID: "a"}, {TaskID: "b"}}, nil)
	if err != nil || len(ids) != 1 || ids[0] != "b" || strings.Join(r.result.Changes.Added, ",") != "BeforeModelCall" {
		t.Fatal(ids, err, r.result.Changes)
	}
	if err = r.opt.validate(); err != nil {
		t.Fatal(err)
	}
	r.opt.Hook = "arbitrary"
	if r.opt.validate() == nil {
		t.Fatal("allowed unknown hook")
	}
}
