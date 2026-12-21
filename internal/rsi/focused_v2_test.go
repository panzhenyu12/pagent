package rsi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewFocusedSplitsAreFrozenAndIndependent(t *testing.T) {
	seen := map[string]bool{}
	for _, split := range []struct {
		name string
		size int
	}{{"focused", 6}, {"heldout", 5}, {"focused-v2", 6}, {"trace-cases", 3}} {
		tasks, err := LoadTasks(filepath.Join("..", "..", "eval", split.name))
		if err != nil || len(tasks) != split.size {
			t.Fatalf("%s: %d %v", split.name, len(tasks), err)
		}
		if _, err := VerifyFixtures(tasks, "", true); err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if task.ToolFree {
				continue
			}
			g := task.Grader
			if !task.ReadOnly || task.FixtureHash == "" || seen[task.FixtureHash] || g.Kind != "regex" || len(g.AnswerRegex) != 1 || g.Command != "" {
				t.Fatal(task.ID)
			}
			seen[task.FixtureHash] = true
			expected := strings.TrimSuffix(strings.TrimPrefix(g.AnswerRegex[0], `^\s*`), `\s*$`)
			if !Grade(context.Background(), g, "", expected).Passed || Grade(context.Background(), g, "", expected+",extra").Passed {
				t.Fatalf("bad grader: %s", task.ID)
			}
		}
	}
}
