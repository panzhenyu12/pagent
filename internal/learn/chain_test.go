package learn

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const chainJSON = `{"kind":"improved","chain":[{"step":1,"quote":"page missing"},{"step":4,"via":"report-73","quote":"ticket-42 issued"},{"step":5,"via":"ticket-42","quote":"verified total"}]}`
const repeatedJSON = `{"kind":"repeated","chain":[{"step":1,"quote":"page missing"},{"step":2,"via":"report-73","quote":"page missing"}]}`
const retestJSON = `{"kind":"retest","chain":[{"step":2,"quote":"page missing"},{"step":3,"via":"report-73","quote":"page missing"}]}`

func chainHistory() []provider.Message {
	h := []provider.Message{provider.NewUserMessage("check report")}
	for _, v := range [][2]string{
		{"read report-73", "page missing"},
		{"read report-73 again", "page missing"},
		{"read report-73 fresh", "page missing"},
		{"refresh report-73", "ticket-42 issued"},
		{"status ticket-42", "verified total"},
	} {
		h = append(h, tracePair("queue", `{"input":"`+v[0]+`"}`, v[1], v[1] == "page missing")...)
	}
	return h
}

func TestDecisionChainReviewAndTimeline(t *testing.T) {
	h := chainHistory()
	claims := `[` + chainJSON + "," + repeatedJSON + "," + retestJSON + `]`
	for _, interrupted := range []bool{true, false} {
		m := &stubProvider{replies: []string{strings.TrimSuffix(initialTask, "}") + `,"local":` + claims + `}`, `{"proposals":[]}`, noGaps}}
		var ds []LocalDecision
		opts := ReviewOptions{Interrupted: interrupted, Automatic: true, OnLocal: func(v []LocalDecision) { ds = v }}
		ps, _, err := DistillBatch(t.Context(), m, provider.TurnRequest{Messages: h}, nil, "", Context, opts)
		if err != nil || len(m.reqs) != 3 || ps[0].Action != "skip" || len(ds) != 3 || ds[0].path() != "1→4→5" || ds[0].FullTurn == interrupted {
			t.Fatal(err, ds, len(m.reqs))
		}
		for i, r := range m.reqs {
			last := r.Messages[len(r.Messages)-1].Content
			if strings.Contains(last, "Eligible steps") != (i == 0) || strings.Contains(last, "report-73") != (i == 0) || strings.Contains(last, `"local":[...]`) != (i == 0) {
				t.Fatal("ledger leaked or repeated", i)
			}
		}
		root := t.TempDir()
		f, _ := NewFeedback(root, root, skill.NewCatalog(nil))
		for range 2 {
			if _, err := f.RecordLocal("private session", ds); err != nil {
				t.Fatal(err)
			}
		}
		f, _ = NewFeedback(root, root, skill.NewCatalog(nil))
		timeline, _ := f.Timeline("")
		stats, _ := f.Report("")
		if !strings.Contains(stats, "local improvements 1 · repeated errors 1 · deliberate retests 1") || !strings.Contains(timeline, "1→4→5") || strings.Contains(timeline, "report-73") || strings.Contains(timeline, "incomplete") != interrupted {
			t.Fatal(stats, timeline)
		}
	}
}

func TestDecisionChainRejectsUnlinkedAndAmbiguousClaims(t *testing.T) {
	h := chainHistory()
	check := func(history []provider.Message, raw string, n int) {
		t.Helper()
		o := ReviewOptions{observations: stepObservations(history, 0)}
		if got := o.localDecisions(history, nil, nil, []byte("["+raw+"]")); len(got) != n {
			t.Fatal(raw, got)
		}
	}
	for _, change := range [][2]string{
		{`"step":4`, `"step":2`}, {`"step":1`, `"step":0`},
		{"ticket-42 issued", "verified total"}, {"report-73", "report-7"},
		{`"via":"ticket-42"`, `"via":"report-73"`},
		{`"quote":"verified total"`, `"quote":"status ticket-42"`},
		{`"improved"`, `"guessed"`},
	} {
		check(h, strings.Replace(chainJSON, change[0], change[1], 1), 0)
	}
	check(h, chainJSON+","+strings.Replace(chainJSON, "improved", "retest", 1), 0)
	h[0].Content = "I already saw the verified total"
	check(h, chainJSON, 0)
	h = chainHistory()
	h[10].ToolResults[0].IsError = true
	check(h, chainJSON, 0)
	h = chainHistory()
	h[8].ToolResults[0].Content += " verified total"
	check(h, chainJSON, 0)
	h = chainHistory()
	h[9].ToolCalls = append(h[9].ToolCalls, provider.ToolCall{ID: "parallel", Name: "queue", Arguments: json.RawMessage(`{"input":"status ticket-43"}`)})
	h[10].ToolResults = append(h[10].ToolResults, provider.ToolResult{CallID: "parallel", ToolName: "queue", Content: "verified total"})
	check(h, chainJSON, 0)
	check(h, strings.Replace(chainJSON, `"step":5`, `"step":5,"action":"status ticket-42"`, 1), 1)
}

func TestIncompleteCaseReviewAndRollback(t *testing.T) {
	root := t.TempDir()
	first := saveVersion(t, root, "", initial(), 1)
	old := readVersion(t, first.SkillPath)
	guides, _ := skill.Discover(".", root)
	example := exampleCase("Retries")
	raw := asJSON(t, Proposal{Action: "merge", SkillName: "trace", Example: &example})
	run := func(review string, limit int) *Proposal {
		t.Helper()
		m := &stubProvider{replies: []string{string(raw), review}}
		got, _, err := DistillWithOptions(t.Context(), m, sampleReq(), guides, "trace", Context, ReviewOptions{Interrupted: true, ReviewChanges: true, MaxCases: limit})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if p := run(keepOne, 0); p.Action != "skip" {
		t.Fatal(p)
	}
	for _, v := range []string{"Task completed", "unrelated quote", "replacement", "review switched proof"} {
		c := example
		switch v {
		case "Task completed":
			c.Turn = v
		case "unrelated quote":
			c.Quote = v
		case "replacement":
			c.Replace = "old"
		case "review switched proof":
			c.Quote = "emitted two attempt IDs"
		}
		b, _ := json.Marshal(c)
		p := run(`{"repairs":[{"id":1,"decision":"revise","example":`+string(b)+`}]}`, 1)
		if p.Action != "skip" || p.memory.Edit != nil {
			t.Fatal(v, p)
		}
	}
	p := run(keepOne, 1)
	if p.Action != "merge" || p.memory.Edit == nil || !p.memory.Edit.Intermediate || p.memory.Edit.Quote != "" || p.memory.Edit.Evidence == "" || p.MarkdownBody != before || readVersion(t, first.SkillPath) != old {
		t.Fatal(p)
	}
	saveVersion(t, root, "", p, 2)
	cs := Cases(root, guides[0])
	content, err := RecallCase(cs, example.Title)
	if err != nil || !strings.Contains(content, `"intermediate":true`) || !strings.Contains(CaseHint(cs), "task unfinished") {
		t.Fatal(err, cs)
	}
	restore, err := PlanRestore(root, "", "trace", 1)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", restore, 3)
	if len(Cases(root, guides[0])) != 0 || readVersion(t, first.SkillPath) != old {
		t.Fatal("lost original")
	}
}

func TestFullDestinationReviewBeforeAddition(t *testing.T) {
	root := t.TempDir()
	p := initial()
	p.MarkdownBody = "# trace\n" + strings.Repeat("a", 7000) + "\n" + strings.Repeat("b", 7000) + "\n" + strings.Repeat("c", 7000) + "\n- Existing condition on the final page."
	saveVersion(t, root, "", p, 1)
	guides, _ := skill.Discover(".", root)
	edit := Change{Kind: "method", Text: "Check queue attempts.", Quote: proof, Scope: "reports"}
	raw := asJSON(t, Proposal{Action: "merge", SkillName: "trace", Changes: []Change{edit}})
	m := &stubProvider{replies: []string{string(raw), `{"repairs":[{"id":1,"decision":"duplicate"}]}`}}
	got, _, err := DistillWithOptions(t.Context(), m, sampleReq(), guides, "trace", Context, ReviewOptions{Interrupted: true, ReviewChanges: true})
	if err != nil || got.Action != "skip" || len(m.reqs) != 2 {
		t.Fatal(err, got)
	}
	if !strings.Contains(m.reqs[1].Messages[0].Content, p.MarkdownBody) {
		t.Fatal("missing intervening or last page")
	}
}

func TestChainIdentityAndSourceBoundaries(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("check the report")}
	for range 3 {
		h = append(h, tracePair("read", `{"key":"report-73"}`, "page missing", true)...)
	}
	next := strings.ReplaceAll(strings.ReplaceAll(repeatedJSON, `"step":2`, `"step":3`), `"step":1`, `"step":2`)
	o := ReviewOptions{observations: stepObservations(h, 0)}
	for _, raw := range []string{next + "," + repeatedJSON, repeatedJSON + "," + next} {
		ds := o.localDecisions(h, nil, nil, []byte("["+raw+"]"))
		if len(ds) != 1 || ds[0].path() != "1→2" {
			t.Fatal(ds)
		}
	}
	// Same signature in two results, without a shared input identifier.
	sig := strings.Replace(repeatedJSON, "report-73", "page missing", 1)
	o.observations[1].args = "other command"
	if len(o.localDecisions(h, nil, nil, []byte("["+sig+"]"))) != 1 {
		t.Fatal("missing error signature")
	}
	for _, arg := range []string{"", "report-73 Bearer " + strings.Repeat("t", 22)} {
		o.observations[1].args = arg
		if strings.Contains(o.localIndex(), "2 read") || len(o.localDecisions(h, nil, nil, []byte("["+sig+"]"))) != 0 {
			t.Fatal("used unindexed result")
		}
	}
	c := localClaim{Link: "report.csv"}
	a := stepObservation{args: "open /east/report.csv"}
	for _, q := range []struct {
		next string
		want bool
	}{
		{"check /east/report.csv", true}, {"check /west/report.csv", false}, {"check /east/report.csv.old", false},
	} {
		if c.linked(a, stepObservation{args: q.next}) != q.want {
			t.Fatal(q)
		}
	}
}

func TestCreateComparedWithReadGuide(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	guides, _ := skill.Discover(".", root)
	req := sampleReq()
	m := &stubProvider{replies: []string{initialTask, `{"proposals":[{"action":"create","skill_name":"new-rule","description":"queue jobs","changes":[{"kind":"method","scope":"jobs","text":"Compare timestamps","quote":"two attempt IDs"}]}]}`, `{"repairs":[{"id":1,"decision":"duplicate"}]}`, noGaps}}
	ps, _, err := DistillBatch(t.Context(), m, req, guides, "trace", Context, ReviewOptions{Interrupted: true, ReviewChanges: true})
	if err != nil || len(m.reqs) != 4 || len(ps) != 1 || ps[0].Action != "skip" || !strings.Contains(m.reqs[2].Messages[0].Content, before) {
		t.Fatal(err, len(m.reqs), ps)
	}
	req.Messages[2].ToolResults[0].Content = "observation one\nobservation two"
	o := ReviewOptions{StepLimited: true, observations: stepObservations(req.Messages, 0)}
	if !strings.Contains(o.comparisonContext(req.Messages, []string{"observation one\nobservation two"}), "observation two") || o.stepEvidence(Change{Quote: "observation one\nobservation two"}) != "" {
		t.Fatal("comparison must not become a primary citation")
	}
}
