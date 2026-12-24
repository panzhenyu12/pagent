package review

import (
	"slices"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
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
		got := ReviewTriggers("rows", tc.prompt, tc.draft, msg)
		if (tc.want == "" && len(got) != 0) || (tc.want != "" && !slices.Equal(got, []string{tc.want})) {
			t.Fatal(tc, got)
		}
	}
	for _, bad := range []string{"[file a.csv | lines 1-2 of 3]\n1: seq,tag,repo\n2: 9,a,x", raw + "unexpected", "[file a.csv | lines 1-3 of 3]\n1: seq,tag,repo\n2: 1,a,x\n3: 1,b,x"} {
		if got := ReviewTriggers("rows", p, "x:b:9", evidencePair("read_file", `{"path":"a.csv"}`, bad)); len(got) > 0 {
			t.Fatal(got)
		}
	}
}

func TestFailedClaims(t *testing.T) {
	fail := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 1\n")
	ok := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 0\n")
	if !slices.Equal(ReviewTriggers("rows", "", "All tests passed.", fail), []string{"test_failed"}) {
		t.Fatal("missing failure")
	}
	for _, draft := range []string{"Build passed", "3 passed, 1 failed", "Tests did not pass", "previous tests passed"} {
		if len(ReviewTriggers("rows", "", draft, fail)) > 0 {
			t.Fatal(draft)
		}
	}
	if len(ReviewTriggers("rows", "", "测试通过", slices.Concat(fail, ok))) != 0 || len(ReviewTriggers("rows", "", "测试通过", nil)) != 0 {
		t.Fatal("stale or absent evidence")
	}
}

func TestContractConflicts(t *testing.T) {
	msg := evidencePair("rg_search", `{"pattern":".","path":"a.csv"}`, "1:seq,k,v\n2:4,a,b\n3:5,c,d")
	prompt := "a.csv integer seq, latest seq per k, all rows eligible. Return every key in format v:k:seq. One line only."
	for _, tc := range []struct{ draft, want string }{
		{"b:a:4,d:c:5", ""}, {"b:a:4", "missing_key"}, {"b:4:a", "sequence_type"}, {"Explanation\nb:a:4", "line_count"}, {"b:a:5,d:c:5", "row_mismatch"},
	} {
		reasons := ReviewTriggers("contract", prompt, tc.draft, msg)
		if tc.want == "" && len(reasons) > 0 || tc.want != "" && !slices.Equal(reasons, []string{tc.want}) {
			t.Fatal(tc, reasons)
		}
		if len(ReviewTriggers("rows", prompt, tc.draft, msg)) != 0 {
			t.Fatal("changed frozen gate")
		}
	}
	if len(ReviewTriggers("contract", "a.csv latest seq per k after filtering, format v:k:seq", "b:a:4", msg)) != 0 {
		t.Fatal("implicit filter")
	}
}

func TestOnlyOneConflictBounce(t *testing.T) {
	answer := func(value string) provider.TurnResponse {
		return provider.TurnResponse{Text: value, StopReason: provider.StopEndTurn}
	}
	p := newMockProvider("stub", "offline", answer("extra\nline"), answer("still\nwrong"), answer("ok"))
	note := agent.ReviewPrompt("Check the output shape.")
	s, err := (Options{ReviewOnDemand: true, ConflictGate: "contract"}).NewSession(agent.SessionConfig{Provider: p, SelfReviewPrompt: note})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, n := range []int{2, 1} {
		r, err := s.RunTurn(t.Context(), "One line only.")
		if err != nil || r.Steps != n {
			t.Fatal(r, err)
		}
	}
	if len(p.requests) != 3 || p.requests[1].Messages[2].Content != note {
		t.Fatal("unexpected review")
	}
}
