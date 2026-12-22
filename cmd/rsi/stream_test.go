package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/rsi"
)

func TestStreamConfigAndRequestBoundary(t *testing.T) {
	t.Chdir("../..")
	t.Setenv("ANTHROPIC_API_KEY", "offline")
	t.Setenv("ANTHROPIC_MODEL", "fixture-model")
	opt, err := rsi.LoadOptions("eval/experiments/m3d/config.json")
	if err != nil {
		t.Fatal(err)
	}
	opt.Policy, opt.Mentor, opt.Concurrency = "claude", "policy", 1
	path := filepath.Join(t.TempDir(), "config.json")
	run := func(input string) (string, error) {
		t.Helper()
		b, err := json.Marshal(opt)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = runStreamBatch(context.Background(), []string{"-config", path}, strings.NewReader(input), &out)
		return out.String(), err
	}
	out, err := run("[]")
	if err != nil || strings.Count(out, "claude:fixture-model") != 2 || strings.Contains(out, "offline") {
		t.Fatal(err)
	}
	for _, bad := range []string{"[{},{}]", "[{}]", "[null]", "[] []", `[{"ID":"a","Text":"x","Tools":[]}]`} {
		if _, err = run(bad); err == nil {
			t.Fatal("accepted invalid request", bad)
		}
	}
	opt.MaxSteps = 1
	if _, err = run("[]"); err == nil {
		t.Fatal("one step cannot include a review")
	}
}
