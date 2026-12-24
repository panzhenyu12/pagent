package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestFilteredEvidence(t *testing.T) {
	p := "data.csv integer seq. Exclude phase=skip before grouping. Latest seq per key. Return every row in format key:val:seq."
	head := evidencePair("rg_search", `{"path":".","pattern":"."}`, "[rg_search truncated: first 2 matching lines/file.]\ndata.csv:1:seq,key,val,phase\ndata.csv:2:1,x,a,ok")
	tail := evidencePair("read_file", `{"path":"data.csv"}`, "[file data.csv | lines 3-6 of 6]\n3: 9,x,b,ok\n4: 10,x,c,skip\n5: 4,y,d,ok\n6: 5,z,e,skip")
	msgs := slices.Concat(head, tail)
	for _, tc := range []struct{ answer, want string }{
		{"x:b:9,y:d:4", ""}, {"x:a:1,y:d:4", "superseded_row"}, {"x:b:9", "missing_key"},
		{"x:c:10,y:d:4", "excluded_row"}, {"x:b:9,x:a:1", "duplicate_key"}, {"x:a:9", "row_mismatch"},
	} {
		got := ReviewTriggers("filtered", p, tc.answer, msgs)
		if tc.want == "" && len(got) > 0 || tc.want != "" && !slices.Equal(got, []string{tc.want}) {
			t.Fatal(tc, got)
		}
	}
	for _, prompt := range []string{p + " Also skip phase=draft.", strings.ReplaceAll(p, "phase=skip", "unknown=skip"), strings.ReplaceAll(p, "before grouping", "after grouping")} {
		if got := ReviewTriggers("filtered", prompt, "x:a:1", msgs); len(got) != 0 {
			t.Fatal(prompt, got)
		}
	}
	conflict := evidencePair("read_file", `{"path":"data.csv"}`, "[file data.csv | lines 2-2 of 6]\n2: 1,x,b,ok")
	for _, partial := range [][]provider.Message{tail, head, slices.Concat(msgs, conflict)} {
		if got := ReviewTriggers("filtered", p, "x:a:1", partial); len(got) != 0 {
			t.Fatal(got)
		}
	}
}

// Exercise actual exec envelopes from a disposable, dependency-free Go module.
func TestConflictAfterBuildAndTestRecovery(t *testing.T) {
	dir := t.TempDir()
	put := func(path, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("go.mod", "module local.example/recovery\n\ngo 1.22\n")
	put("sum_test.go", "package sample\nimport \"testing\"\nfunc TestSum(t *testing.T){if sum(2,3)!=5 {t.Fatal(\"unexpected sum\")}}\n")
	run := func(cmd string, success bool) []provider.Message {
		t.Helper()
		args, _ := json.Marshal(map[string]string{"command": cmd})
		text, err := tool.NewExecTool(dir).Handler(t.Context(), args)
		if err != nil || strings.HasPrefix(text, "exit_code: 0\n") != success {
			t.Fatalf("%s: %v %s", cmd, err, text)
		}
		return evidencePair("exec", string(args), text)
	}
	put("sum.go", "package sample\nfunc sum(x,y int)int{return missing}\n")
	badBuild := run("go build ./...", false)
	if got := ReviewTriggers("filtered", "", "Build passed", badBuild); !slices.Equal(got, []string{"build_failed"}) {
		t.Fatal(got)
	}
	put("sum.go", "package sample\nfunc sum(x,y int)int{return x-y}\n")
	build := run("go build ./...", true)
	failed := run("go test ./...", false)
	if got := ReviewTriggers("filtered", "", "Tests passed", slices.Concat(build, failed)); !slices.Equal(got, []string{"test_failed"}) {
		t.Fatal(got)
	}
	put("sum.go", "package sample\nfunc sum(x,y int)int{return x+y}\n")
	passed := run("go test ./...", true)
	for _, answer := range []string{"Tests passed", "Build passed"} {
		if got := ReviewTriggers("filtered", "", answer, slices.Concat(badBuild, build, failed, passed)); len(got) > 0 {
			t.Fatal(got)
		}
	}
}
