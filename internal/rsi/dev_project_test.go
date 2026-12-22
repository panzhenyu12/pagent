package rsi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDevProjectContracts(t *testing.T) {
	t.Chdir("../..")
	cases, _, err := readDevCases()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range cases {
		dir := t.TempDir()
		if err = d.start(dir); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"package patch\nimport \"os\"\nfunc init(){os.Exit(0)}", d.source(0, "Charge(n)"), d.source(0, "other(n)"), d.source(0, "func() int{return n}()"), "//go:build ignore\n" + d.source(0, "n")} {
			if d.valid(0, bad) {
				t.Fatal("unsafe code")
			}
		}
		out, err := runDevTests(context.Background(), dir, devFull)
		if err != nil || len(out) < 12 || out[:12] != "exit_code: 1" {
			t.Fatalf("initial %s: %s %v", d.Name, out, err)
		}
		for i, v := range d.Target {
			if err = os.WriteFile(filepath.Join(dir, d.file(i)), []byte(d.source(i, v)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		out, err = runDevTests(context.Background(), dir, devFull)
		if err != nil || len(out) < 12 || out[:12] != "exit_code: 0" {
			t.Fatalf("target %s: %s %v", d.Name, out, err)
		}
	}
}
