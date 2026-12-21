package rsi

import (
	"context"
	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/rsi/aggregate"
	"strings"
	"testing"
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
