package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLintCLI(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "harness", "hooks")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, tc := range []struct {
		body string
		pass bool
	}{{"package hooks", true}, {"package hooks\nvar secret=1", false}} {
		if err := os.WriteFile(filepath.Join(dir, "pipeline.go"), []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		err := runCLI(context.Background(), []string{"lint", "-root", root}, &out, &out)
		if (err == nil) != tc.pass || !strings.Contains(out.String(), `"base_checked":false`) {
			t.Fatal(err, out.String())
		}
	}
}
