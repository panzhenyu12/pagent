package rsi

import (
	"slices"
	"testing"
)

func TestTagsRequireActiveMethods(t *testing.T) {
	var old, next hookSource
	if err := old.parse("pipeline.go", []byte("package hooks\nfunc NewPipeline()Pipeline{return NoopPipeline{}}")); err != nil {
		t.Fatal(err)
	}
	if err := next.parse("bad.go", []byte("package")); err == nil {
		t.Fatal("bad syntax")
	}
	if err := next.parse("pipeline.go", []byte(`package hooks
 func NewPipeline()Pipeline{return &sample{}}
 func (*sample) BeforeModelCall()ModelCallAdvice{return advise()}
 func (*sample) BeforeComplete()CompleteAdvice{return CompleteAdvice{BouncePrompt:"ok"}}
 func (*sample) PostProcessToolOutput()string{return "change"}
 func (*sample) RegisterExtraTools(r ToolRegistrar){r.Register(tool);return}
 func (*sample) Helper(){}
 func (unused) BeforeCompact()CompactAdvice{return CompactAdvice{ProtectRecentTurns:4}}
 `)); err != nil {
		t.Fatal(err)
	}
	var c Changes
	c.tagHooks(old, next)
	if len(c.Added) != 4 || !slices.Equal(c.Components, []string{"control_flow", "output_plumbing", "client_tool"}) || typeName(nil) != "" {
		t.Fatal(c)
	}
	var same Changes
	same.tagHooks(next, next)
	if same.Novel(nil) || len(same.Components) > 0 {
		t.Fatal("credited unchanged methods")
	}
	var empty hookSource
	if err := empty.parse("empty.go", []byte("package hooks\nfunc NewPipeline() Pipeline{return sample{}}\nfunc(sample) BeforeComplete()CompleteAdvice{return CompleteAdvice{BouncePrompt:\"\"}}")); err != nil {
		t.Fatal(err)
	}
	same.tagHooks(old, empty)
	if same.Novel(nil) {
		t.Fatal("credited empty advice")
	}
}
