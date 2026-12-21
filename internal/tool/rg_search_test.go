package tool

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRGSearchPerFileTruncation(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep is not installed")
	}
	root := t.TempDir()
	def := NewRGSearchTool(root)
	writeTestFile(t, filepath.Join(root, "a:1.txt"), "hit:1\nnot\nhit:2\nnot\nnot\nhit:secret\n")
	writeTestFile(t, filepath.Join(root, "b.txt"), "hit\nhit\n")
	writeTestFile(t, filepath.Join(root, "c.txt"), "hit\nhit\nhit:secret\n")
	out, err := def.Handler(context.Background(), json.RawMessage(`{"pattern":"hit","max_results":2}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[rg_search truncated", `read_file(path="a:1.txt", start_line=6, end_line=124)`, `read_file(path="c.txt", start_line=3, end_line=121)`, "a:1.txt:3:hit:2", "b.txt:2:hit"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	for _, bad := range []string{root, `path="b.txt"`, "secret"} {
		if strings.Contains(out, bad) {
			t.Errorf("unexpected %q in %s", bad, out)
		}
	}
	single, err := def.Handler(context.Background(), json.RawMessage(`{"pattern":"hit","max_results":2,"path":"b.txt"}`))
	if err != nil || single != "1:hit\n2:hit" {
		t.Fatalf("exact limit must not warn or alter single-file output: %q %v", single, err)
	}
}

func TestRGSearchDefaultAndHardLimit(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep is not installed")
	}
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "long.csv"), strings.Repeat("row\n", 201))
	def := NewRGSearchTool(root)
	out, err := def.Handler(context.Background(), json.RawMessage(`{"pattern":".","path":"long.csv"}`))
	if err != nil || strings.Count(out, ":row") != 50 || !strings.Contains(out, `read_file(path="long.csv", start_line=51, end_line=169)`) {
		t.Fatalf("default limit: %s %v", out, err)
	}
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	guarded := WrapWithOutputGuard(store, DefaultOutputGuardConfig(), def.Name, def.Handler)
	out, err = guarded(context.Background(), json.RawMessage(`{"pattern":"row","max_results":500}`))
	if err != nil || !strings.Contains(out, "[output truncated") || !strings.Contains(out, `read_file(path="long.csv", start_line=201, end_line=319)`) {
		t.Fatalf("missing notice in guarded preview: %s %v", out, err)
	}
}

func TestRGSearchContinuationFitsOutputGuard(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep is not installed")
	}
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "long.txt"), strings.Repeat("foo\n", 200))
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := DefaultOutputGuardConfig()
	cfg.MaxLines = 80
	search := NewRGSearchToolWithGuard(root, cfg)
	out, err := search.Handler(context.Background(), json.RawMessage(`{"pattern":"foo"}`))
	if err != nil || !strings.Contains(out, `read_file(path="long.txt", start_line=51, end_line=129)`) {
		t.Fatalf("bad continuation range: %q %v", out, err)
	}
	read := NewReadFileTool(root)
	guarded := WrapWithOutputGuard(store, cfg, read.Name, read.Handler)
	page, err := guarded(context.Background(), json.RawMessage(`{"path":"long.txt","start_line":51,"end_line":129}`))
	if err != nil || !strings.HasPrefix(page, "[file long.txt | lines 51-129 of 200]") || strings.Count(page, ": foo") != 79 {
		t.Fatalf("continuation was folded: %q %v", page, err)
	}
}
