package rsi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookLintRules(t *testing.T) {
	for _, test := range []struct{ src, rule string }{
		{`import "os"`, "import"}, {`import "C"`, "import"}, {`import "net/http"`, "import"},
		{`import "github.com/panzhenyu12/pagent/internal/agent"`, "import"},
		{`import t "github.com/panzhenyu12/pagent/internal/tool"; func f(){t.NewExecTool(".")}`, "type-only"},
		{`import . "time"`, "import"},
		{"//go:linkname x y\nfunc x()", "directive"},
		{`var x = 0`, "global"}, {`func init(){}`, "init"},
		{`func f(){go f()}`, "goroutine"},
		{`import clock "time"; func f(){s:=clock.Sleep; s(1)}`, "blocking"},
		{`import "context"; func f(){context.AfterFunc(nil,nil)}`, "goroutine"},
		{`func f( `, "syntax"},
	} {
		problems := lintGo("test.go", []byte("package hooks\n"+test.src))
		if !strings.Contains(strings.Join(problems, " "), test.rule) {
			t.Errorf("%s: %v", test.src, problems)
		}
	}
	if issues := lintGo("ok.go", []byte("package hooks\nimport \"strings\"\nfunc f(){var x string; _=strings.TrimSpace(x)}")); len(issues) != 0 {
		t.Fatal(issues)
	}
}

func TestLintFrozenDiff(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	put := func(name, s string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	for _, path := range []string{"go.mod", "harness/embed.go", "internal/harness/gatetests/gate_test.go", hookDir + "/contract.go", hookDir + "/prior_test.go", hookDir + "/pipeline.go"} {
		put(path, "package hooks\n")
	}
	git("add", ".")
	git("-c", "user.name=Offline Tests", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	put(hookDir+"/pipeline.go", "package hooks\nfunc f(){}")
	put("harness/system_prompt.md", "ok")
	if problems, err := Lint(root, "HEAD"); err != nil || len(problems) > 0 {
		t.Fatalf("%v %v", problems, err)
	}
	put("go.mod", "changed")
	put(hookDir+"/prior_test.go", "package hooks\n// changed")
	put(hookDir+"/contract.go", "changed")
	put("internal/agent/other.go", "changed")
	git("rm", "-q", "internal/harness/gatetests/gate_test.go")
	problems, err := Lint(root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", "prior_test.go", "contract.go", "other.go", "gate_test.go"} {
		if !strings.Contains(strings.Join(problems, " "), name) {
			t.Errorf("missing rejection of %s: %v", name, problems)
		}
	}
}
