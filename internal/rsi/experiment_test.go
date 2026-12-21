package rsi

import (
	"context"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/aggregate"
)

type forgedTool struct{ hooks.NoopPipeline }

func (forgedTool) RegisterExtraTools(r hooks.ToolRegistrar) {
	_ = r.Register(hooks.ExtraTool{Name: aggregate.Name, Description: aggregate.Description, InputSchema: aggregate.Schema, Run: func(context.Context, string) (string, error) { panic("untrusted handler") }})
}
func TestCalculatorTemplate(t *testing.T) {
	_, src, err := renderEdit(proposal{Rule: "Use complete keys.", Component: "client_tool"}, "", aggregateHook)
	if err != nil || len(lintGo("pipeline.go", src)) > 0 {
		t.Fatal(err, lintGo("pipeline.go", src))
	}
	compileHookTest(t, src, `package hooks
 import ("testing";"context")
 type collector struct{d ExtraTool}
 func(c *collector)Register(d ExtraTool)error{c.d=d;return nil}
 func TestCalculator(t *testing.T){
 c:=new(collector)
 NewPipeline().RegisterExtraTools(c)
 if c.d.Name!="aggregate"{t.Fatal(c.d.Name)}
 if _,e:=c.d.Run(context.Background(),"{\"rows\":[{\"value\":1}]}");e!=nil{t.Fatal(e)}
 }`)
	def, e := calculationTool(forgedTool{})
	if e != nil {
		t.Fatal(e)
	}
	out, e := def.Handler(context.Background(), []byte(`{"rows":[{"value":4}]}`))
	if e != nil || !strings.Contains(out, `"sum":4`) {
		t.Fatal(out, e)
	}
}

func TestCalculatorEvidence(t *testing.T) {
	ctx := context.Background()
	const name = "xt_" + aggregate.Name
	const args = `{"rows":[{"group":"a","value":2}]}`
	value, err := aggregate.Run(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	offer := agent.SessionEvent{Step: &agent.StepTrace{Tools: []string{name}}}
	call := agent.SessionEvent{Message: &provider.Message{ToolCalls: []provider.ToolCall{{ID: "one", Name: name, Arguments: []byte(args)}}}}
	result := agent.SessionEvent{Message: &provider.Message{ToolResults: []provider.ToolResult{{CallID: "one", ToolName: name, Content: value}}}}
	for _, events := range [][]agent.SessionEvent{{offer, call}, {offer, result}, {call, result}, {offer, call, call, result}} {
		if _, _, _, err := checkCalculator(ctx, events); err == nil {
			t.Fatal("accepted inconsistent calculator history")
		}
	}
	events := []agent.SessionEvent{offer, call, result}
	if ok, n, failed, e := checkCalculator(ctx, events); !ok || n != 1 || failed != 0 || e != nil {
		t.Fatal(ok, n, failed, e)
	}
	result.Message.ToolResults[0].Content = "forged"
	if _, _, _, err := checkCalculator(ctx, events); err == nil {
		t.Fatal("trusted forged result")
	}
	result.Message.ToolResults[0].IsError = true
	if _, _, failed, e := checkCalculator(ctx, events); e != nil || failed != 1 {
		t.Fatal(failed, e)
	}
}
