package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvolutionCommandBoundary(t *testing.T) {
	t.Chdir(t.TempDir())
	var out, log bytes.Buffer
	run := func(args ...string) error { return runCLI(context.Background(), args, &out, &log) }
	for _, bad := range [][]string{{"run"}, {"run", "-domain", "x", "positional"}, {"heldout", "-domain", "../x"}, {"heldout", "-domain", "demo", "-round", "0"}} {
		if run(bad...) == nil {
			t.Fatal(bad)
		}
	}
	dir := "runs/demo/r01"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte(`{"outcome":"promoted","decision":{"critical_regressions":["private"]},"audit":{"pairs":15,"before":0.6,"after":0.8,"pass":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("heldout", "-domain", "demo"); err != nil || !strings.Contains(out.String(), `"pairs": 15`) || strings.Contains(out.String(), "private") {
		t.Fatal(err, out.String())
	}
}
