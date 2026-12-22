package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestScopedRetry(t *testing.T) {
	a := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 1\n")
	b := evidencePair("exec", `{"command":"go test ./pkg"}`, "exit_code: 0\n")
	c := evidencePair("exec", `{"command":"go test ./..."}`, "exit_code: 0\n")
	if !slices.Equal(ReviewTriggers("outcomes", "", "go test ./... passed", slices.Concat(a, b)), []string{"failed_command"}) ||
		len(ReviewTriggers("outcomes", "", "go test ./pkg passed", slices.Concat(a, b))) != 0 ||
		len(ReviewTriggers("outcomes", "", "go test ./... passed", slices.Concat(a, b, c))) != 0 {
		t.Fatal("unrelated success cannot supersede failure")
	}
}

func TestOutcomes(t *testing.T) {
	p := "runs.csv. Exclude stage=lab before grouping. Take the latest seq per app+zone. Then list all seq where check=bad."
	zh := "核对 runs.csv。先排除 stage 为 lab 的记录，取每个 zone+app 的最大 seq，再列出全部 check=bad 的 seq。"
	text := "[file runs.csv | lines 1-6 of 6]\n1: app,zone,seq,stage,check\n2: a,x,3,prod,bad\n3: a,x,5,prod,ok\n4: a,y,2,prod,bad\n5: b,y,9,lab,bad\n6: b,y,6,prod,bad"
	msgs := evidencePair("read_file", `{"path":"runs.csv"}`, text)
	for _, prompt := range []string{p, zh} {
		for answer, want := range map[string]string{"6，2": "", "2 \n 6": "", "6": "missing_outcome", "3,6": "superseded_row", "5,6": "wrong_outcome", "9,2": "excluded_row", "7": "unknown_seq", "two": ""} {
			got := ReviewTriggers("outcomes", prompt, answer, msgs)
			if want == "" && len(got) > 0 || want != "" && !slices.Equal(got, []string{want}) {
				t.Fatal(prompt, answer, got)
			}
		}
	}
	for _, q := range []string{p + " Only the first result.", p + " Skip app=b.", strings.Replace(p, "zone", "other", 1), strings.Replace(p, "before", "after", 1)} {
		if len(ReviewTriggers("outcomes", q, "6", msgs)) > 0 {
			t.Fatal(q)
		}
	}
	if len(ReviewTriggers("outcomes", p, "6", evidencePair("read_file", `{"path":"runs.csv"}`, strings.Replace(text, "of 6", "of 7", 1)))) > 0 {
		t.Fatal("incomplete file")
	}
}

func TestOutcomePages(t *testing.T) {
	p := "runs.csv. Exclude stage=lab before grouping. Take the latest seq per app+zone. Then list all seq where check=bad."
	head := evidencePair("rg_search", `{"pattern":".","path":"runs.csv"}`, "[output truncated: total 3 lines, 189 bytes | saved as artifact_id=\"art_001_abcdef\"]")
	page := func(s string) []provider.Message {
		return evidencePair("read_artifact", `{"artifact_id":"art_001_abcdef"}`, s)
	}
	a := page("[artifact art_001_abcdef | lines 1-2 of 3]\n1: 1:app,zone,seq,stage,check\n2: 2:a,x,3,prod,bad")
	b := page("[artifact art_001_abcdef | lines 3-3 of 3]\n3: 3:a,y,6,prod,bad")
	expected := []string{"missing_outcome"}
	if got := ReviewTriggers("outcome-pages", p, "List\n**3**", slices.Concat(head, b, a)); !slices.Equal(got, expected) {
		t.Fatal(got)
	}
	for _, msgs := range [][]provider.Message{slices.Concat(head, a), slices.Concat(a, b), slices.Concat(head, b)} {
		if got := ReviewTriggers("outcome-pages", p, "3", msgs); len(got) != 0 {
			t.Fatal("incomplete evidence", got)
		}
	}
	for _, answer := range []string{"3、6", "List\n**6, 3**", "3,6\nother\n2,8", "3 in one zone"} {
		if got := ReviewTriggers("outcome-pages", p, answer, slices.Concat(head, a, b)); len(got) != 0 {
			t.Fatal(answer, got)
		}
	}
}
