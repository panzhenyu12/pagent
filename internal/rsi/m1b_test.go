package rsi

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestM1BFrozenSuites(t *testing.T) {
	ids, fixtures := map[string]TaskSpec{}, map[string]bool{}
	for _, split := range []string{"tasks", "focused", "heldout"} {
		tasks, err := LoadTasks(filepath.Join("..", "..", "eval", split))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyFixtures(tasks, "", true); err != nil {
			t.Fatal(err)
		}
		sentinels := 0
		for _, task := range tasks {
			if prev, ok := ids[task.ID]; ok {
				prev.SourcePath = task.SourcePath
				if split != "focused" || !reflect.DeepEqual(prev, task) {
					t.Fatal("overlap with holdout or drift in shared training task", task.ID)
				}
				continue
			}
			ids[task.ID] = task
			if task.ToolFree {
				sentinels++
				if !task.Critical || task.FixtureDir != "" {
					t.Fatal("invalid sentinel", task.ID)
				}
			} else {
				if !task.ReadOnly || task.FixtureHash == "" || fixtures[task.FixtureHash] {
					t.Fatal("unsafe or shared fixture", task.ID)
				}
				fixtures[task.FixtureHash] = true
			}
			g := task.Grader
			if g.Kind != "regex" || len(g.AnswerRegex) != 1 || g.Command != "" {
				t.Fatal("unexpected grader", task.ID)
			}
			expected := strings.TrimSuffix(strings.TrimPrefix(g.AnswerRegex[0], `^\s*`), `\s*$`)
			if !Grade(context.Background(), g, "", expected).Passed || Grade(context.Background(), g, "", expected+",bogus").Passed || Grade(context.Background(), g, "", "").Passed {
				t.Fatal("grader failed positive/negative controls", task.ID)
			}
		}
		if split != "heldout" && (len(tasks) < 6 || len(tasks) > 8 || sentinels != 0) {
			t.Fatal("training split")
		}
		if split == "heldout" && (len(tasks) < 5 || len(tasks) > 6 || sentinels < 2) {
			t.Fatal("heldout split")
		}
	}
}

func TestReadOnlyTrialExcludesShellAndWrites(t *testing.T) {
	p := &evalStubProvider{writeContent: "blocked"}
	trials, err := RunEval(context.Background(), RunConfig{
		Tasks:         []TaskSpec{{ID: "readonly", ReadOnly: true, Prompt: "inspect", Grader: GraderSpec{AnswerRegex: []string{"done"}}}},
		TrialsPerTask: 1, OutDir: t.TempDir(), ProviderFactory: func(context.Context) (provider.Provider, error) { return p, nil },
	})
	if err != nil || !trials[0].Grade.Passed || len(p.seenTools) == 0 {
		t.Fatal("readonly trial", err)
	}
	for _, names := range p.seenTools {
		if strings.Join(names, ",") != "rg_search,read_file,read_artifact" {
			t.Fatalf("unexpected trial tools: %v", names)
		}
	}
}
