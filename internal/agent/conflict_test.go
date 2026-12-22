package agent

import (
	"slices"
	"testing"
)

func TestExplicitConflicts(t *testing.T) {
	p := "From a.csv, latest seq per repo, all rows eligible, format repo:tag:seq"
	raw := "[file a.csv | lines 1-3 of 3]\n1: seq,tag,repo\n2: 9,b,x\n3: 1,a,x\n"
	msg := evidencePair("read_file", `{"path":"a.csv"}`, raw)
	for _, tc := range []struct{ prompt, draft, want string }{
		{p, "x:b:9", ""}, {p, "x:a:9", "row_mismatch"}, {p, "x:a:1", "superseded_row"},
		{p, "b:x:9", "row_mismatch"}, {p, "unclear", ""},
		{"From a.csv latest seq per repo after filtering, format repo:tag:seq", "x:a:1", ""},
		{"a.csv b.csv format repo:tag:seq", "x:a:9", ""},
		{"读 a.csv 全部行参与，每个 repo 的最大 seq，格式 tag:repo:seq", "a:x:1", "superseded_row"},
	} {
		got := ReviewTriggers(true, tc.prompt, tc.draft, msg)
		if (tc.want == "" && len(got) != 0) || (tc.want != "" && !slices.Equal(got, []string{tc.want})) {
			t.Fatal(tc, got)
		}
	}
	for _, bad := range []string{"[file a.csv | lines 1-2 of 3]\n1: seq,tag,repo\n2: 9,a,x", raw + "unexpected", "[file a.csv | lines 1-3 of 3]\n1: seq,tag,repo\n2: 1,a,x\n3: 1,b,x"} {
		if got := ReviewTriggers(true, p, "x:b:9", evidencePair("read_file", `{"path":"a.csv"}`, bad)); len(got) > 0 {
			t.Fatal(got)
		}
	}
}

func TestFailedClaims(t *testing.T) {
	fail := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 1\n")
	ok := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 0\n")
	if !slices.Equal(ReviewTriggers(true, "", "All tests passed.", fail), []string{"test_failed"}) {
		t.Fatal("missing failure")
	}
	for _, draft := range []string{"Build passed", "3 passed, 1 failed", "Tests did not pass", "previous tests passed"} {
		if len(ReviewTriggers(true, "", draft, fail)) > 0 {
			t.Fatal(draft)
		}
	}
	if len(ReviewTriggers(true, "", "测试通过", slices.Concat(fail, ok))) != 0 || len(ReviewTriggers(true, "", "测试通过", nil)) != 0 {
		t.Fatal("stale or absent evidence")
	}
}
