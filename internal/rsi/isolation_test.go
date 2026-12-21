package rsi

import (
	"context"
	"github.com/panzhenyu12/pagent/internal/provider"
	"testing"
)

func TestTrialIsolation(t *testing.T) {
	cfg := RunConfig{Tasks: []TaskSpec{{ID: "a/b", Prompt: "one", ToolFree: true}}, OutDir: t.TempDir(), TrialsPerTask: 1, ProviderFactory: func(context.Context) (provider.Provider, error) { return &evalStubProvider{}, nil }}
	if _, err := RunEval(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := RunEval(context.Background(), cfg); err == nil {
		t.Fatal("reused old trace")
	}
	cfg.OutDir = t.TempDir()
	cfg.Tasks = append(cfg.Tasks, TaskSpec{ID: "a_b"})
	if _, err := RunEval(context.Background(), cfg); err == nil {
		t.Fatal("colliding filenames")
	}
	t1 := TrialResult{TaskID: "same", Validity: ValidityOK}
	one, dup := []TrialResult{t1}, []TrialResult{t1, t1}
	if !ComparePaired(one, dup, .15).Invalid || !ComparePaired(dup, one, .15).Invalid {
		t.Fatal("silently overwrote duplicate")
	}
}
