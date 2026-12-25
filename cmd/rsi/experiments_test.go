package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestExperimentHelpAndAliases(t *testing.T) {
	var out, diagnostics bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		diagnostics.Reset()
		return runCLI(t.Context(), args, &out, &diagnostics)
	}
	if err := run("help"); err != nil || !strings.Contains(out.String(), "export") || strings.Contains(out.String(), "dev-check") {
		t.Fatal(err, out.String())
	}
	if err := run("exp", "help"); err != nil || !strings.Contains(out.String(), "dev-check") {
		t.Fatal(err, out.String())
	}
	for _, args := range [][]string{{"exp", "dev-check"}, {"dev-check"}} {
		if err := run(args...); err == nil || !strings.Contains(err.Error(), "expected dev-check") {
			t.Fatal(args, err)
		}
	}
	if err := run("exp", "export"); err == nil {
		t.Fatal("unexpected experiment")
	}
}
