package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"
)

func TestExperienceCLI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "journal")
	var output bytes.Buffer
	run := func(ok bool, action string, options ...string) {
		t.Helper()
		output.Reset()
		args := append([]string{"experience", action, "-file", file}, options...)
		if err := runCLI(t.Context(), args, &output, io.Discard); ok != (err == nil) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	run(true, "observe", "-source", "example", "-note", "Field copied from the previous event.")
	run(false, "draft", "-from", "0")
	run(true, "draft", "-from", "1", "-rule", "Verify the row.", "-scope", "Row references", "-except", "Ambiguous sources", "-check-contract")
	run(true, "export", "-version", "1")
	var rules []struct {
		Rule      string `json:"rule"`
		OnDemand  bool   `json:"on_demand"`
		Conflicts bool   `json:"conflicts_only"`
		Contract  bool   `json:"check_contract"`
	}
	if err := json.Unmarshal(output.Bytes(), &rules); err != nil || len(rules) != 2 || !rules[1].Contract || !rules[1].OnDemand || !rules[1].Conflicts || rules[1].Rule != "Verify the row." {
		t.Fatal(output.String(), err)
	}
	run(false, "enable", "-version", "1", "-confirm")
	run(false, "verify", "-version", "1")
	run(false, "rollback", "-version", "1", "-confirm")
	run(true, "show")
}
