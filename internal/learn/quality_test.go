package learn

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestReviewRegressionAcrossTurns(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("inspect queues")}
	h = append(h, tracePair("inspect", "{}", "previous observation: first worker idle", false)...)
	h = append(h, provider.NewUserMessage("check again"))
	h = append(h, tracePair("inspect", "{}", "current observation: second worker busy", false)...)
	h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "first worker was idle"},
		provider.NewUserMessage("review reminder"),
		provider.Message{Role: provider.RoleAssistant, Content: "first worker still idle"})
	req := provider.TurnRequest{Messages: h}
	const task = `{"goal":"observe","criteria":"current state","outcome":"partial","lessons":[],"mistakes":["review changed historical to current"],"compare":["second worker busy","first worker idle","review reminder","first worker still idle"]}`
	const plan = `{"proposals":[{"action":"create","skill_name":"workers","description":"Inspect workers","changes":[{"kind":"add","scope":"queues","text":"- Separate historical checks from fresh ones.","reason":"different workers","quote":"second worker busy"}]}]}`
	m := &stubProvider{replies: []string{task, plan, keepOne, noGaps}}
	o := ReviewOptions{Automatic: true, ReviewChanges: true, Synthetic: map[int]bool{7: true}}
	ps, _, err := DistillBatch(t.Context(), m, req, nil, "", Context, o)
	if err != nil || len(ps) != 1 || ps[0].Action != "create" || len(m.reqs) != 4 {
		t.Fatal(ps, err)
	}
	last := func(i int) string { a := m.reqs[i].Messages; return a[len(a)-1].Content }
	if !strings.Contains(last(1), "final 1 user-role") || !strings.Contains(last(1), "review changed historical") || strings.Contains(last(3), "review changed historical") || !strings.Contains(last(3), "revision") {
		t.Fatal("lost task mistake or contaminated independent audit")
	}
	audit := last(2)
	if len(m.reqs[2].Messages) != 1 || !strings.Contains(audit, "Latest user turn starts at [3]") || !strings.Contains(audit, "inspect[2]") || !strings.Contains(audit, "inspect[5]") || strings.Contains(audit, "review reminder") || strings.Contains(audit, "first worker still idle") || strings.Contains(audit, "review changed historical") {
		t.Fatal(audit)
	}
	// The earlier observation is useful for comparison but ineligible as
	// the sole evidence of a new automatic rule, even with reviewer approval.
	old := strings.Replace(plan, "second worker busy", "first worker idle", 1)
	// Single-proposal retries can originate from a checkpoint without
	// EvidenceStart. The original turn still sets the boundary.
	single := strings.TrimSuffix(strings.TrimPrefix(old, `{"proposals":[`), "]}")
	m = &stubProvider{replies: []string{single, keepOne}}
	if p, _, err := DistillWithOptions(t.Context(), m, req, nil, "", Context, o); err != nil || p.Action != "skip" {
		t.Fatal("earlier evidence accepted on retry", p, err)
	}
	for _, auto := range []bool{true, false} {
		m = &stubProvider{replies: []string{task, old, keepOne, noGaps}}
		o.Automatic = auto
		ps, _, err = DistillBatch(t.Context(), m, req, nil, "", Context, o)
		if err != nil || len(ps) != 1 || (ps[0].Action == "skip") != auto {
			t.Fatal(auto, ps, err)
		}
	}
}

func TestComparisonContextOnlyContainsEligibleObservations(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("verify")}
	for _, pair := range [][]provider.Message{
		tracePair("find", "{}", "same reply", false), tracePair("find", "{}", "same reply", false),
		tracePair("read_skill", "{}", "old guidance", false),
		tracePair("find", `{"q":"query echoed"}`, "query echoed", false),
		tracePair("find", "{}", "failure detail", true),
		tracePair("find", "{}", "original secret Bearer abcdefghijklmnop", false),
		tracePair("find", "{}", "first source", false),
		tracePair("find", "{}", "second source", false),
	} {
		h = append(h, pair...)
	}
	text := (ReviewOptions{}).comparisonContext(h, []string{"same reply", "old guidance", "query echoed", "failure detail", "original secret", "second source", "first source", "first source"})
	if strings.Count(text, "returned context") != 2 || strings.Index(text, "first source") >= strings.Index(text, "second source") || strings.Contains(text, "secret") {
		t.Fatal(text)
	}
}

func TestQualityReviewRedirectsAndDemotesWithoutEditingOriginal(t *testing.T) {
	root := t.TempDir()
	saved := saveVersion(t, root, "", initial(), 1)
	old := readVersion(t, saved.SkillPath)
	ss, _ := skill.Discover(".", root)
	a := correction
	a.Kind, a.Target, a.Text = "add", "", "- Always inspect attempt IDs."
	draft, _ := json.Marshal(map[string]any{"proposals": []Proposal{
		{Action: "create", SkillName: "misc", Description: "Miscellaneous", Changes: []Change{a}},
	}})
	example := exampleCase("retry")
	revised, _ := json.Marshal(map[string]any{"proposals": []Proposal{
		{Action: "merge", SkillName: "trace", Changes: []Change{correction}, Example: &example},
	}})
	const reroute = `{"repairs":[{"id":1,"decision":"replan","reason":"correct trace instead and move incident to an example"}]}`
	const approve = `{"repairs":[{"id":1,"decision":"keep"},{"id":2,"decision":"keep"}]}`
	m := &stubProvider{replies: []string{initialTask, string(draft), reroute, noGaps, string(revised), approve}}
	o := ReviewOptions{Automatic: true, ReviewChanges: true, MaxCases: 1}
	ps, _, err := DistillBatch(t.Context(), m, sampleReq(), ss, "trace", Context, o)
	if err != nil || len(ps) != 1 || len(m.reqs) != 6 {
		t.Fatal(err, len(ps), len(m.reqs))
	}
	p := ps[0]
	if p.SkillName != "trace" || len(p.Changes) != 1 || p.Changes[0] != correction || p.memory.Edit == nil || p.memory.Edit.Title != "retry" || readVersion(t, saved.SkillPath) != old {
		t.Fatal(p)
	}
	last := func(i int) string { a := m.reqs[i].Messages; return a[len(a)-1].Content }
	if !strings.Contains(last(2), "Destination: misc") || !strings.Contains(last(2), "Trace jobs") || strings.Contains(last(3), "correct trace instead") || !strings.Contains(last(4), "correct trace instead") || !strings.Contains(last(5), correction.Target) || strings.Contains(last(5), `"decision":"replan"`) {
		t.Fatal("unexpected repair scope")
	}
	saveVersion(t, root, "", p, 2)
	if got := Cases(root, ss[0]); len(got) != 1 || got[0].Quote != "" {
		t.Fatal(got)
	}
}

func TestQualityReviewDuplicateAndConsolidation(t *testing.T) {
	root := t.TempDir()
	pr := initial()
	pr.MarkdownBody = "# Jobs\n- Check the queue timestamp.\n- Verify the queue clock."
	saveVersion(t, root, "", pr, 1)
	ss, _ := skill.Discover(".", root)
	c := Change{Kind: "consolidate", Target: "- Check the queue timestamp.", Also: "- Verify the queue clock.", Text: "- Check queue time and clock.", Scope: "queue", Reason: "observed", Quote: proof}
	d := Change{Kind: "add", Text: "- Inspect queue time.", Scope: "queue", Reason: "observed", Quote: proof}
	raw, _ := json.Marshal(map[string]any{"proposals": []Proposal{{Action: "merge", SkillName: "trace", Changes: []Change{c, d}}, {Action: "create", SkillName: "extra", Description: "Another guide", Changes: []Change{d}}}})
	m := &stubProvider{replies: []string{initialTask, string(raw), `{"repairs":[{"id":1,"decision":"keep"},{"id":2,"decision":"duplicate"}]}`, `{"repairs":[{"id":1,"decision":"duplicate"}]}`, noGaps}}
	ps, _, err := DistillBatch(t.Context(), m, sampleReq(), ss, "trace", Context, ReviewOptions{ReviewChanges: true})
	if err != nil || len(ps) != 1 || len(m.reqs) != 5 || ps[0].MarkdownBody != "# Jobs\n"+c.Text || !strings.Contains(ps[0].CheckSummary(), "1 duplicates") || !strings.Contains(m.reqs[3].Messages[0].Content, c.Text) {
		t.Fatal(err, ps, len(m.reqs))
	}
	peer := m.reqs[3].Messages[0].Content
	if !strings.Contains(peer, c.Also) || !strings.Contains(peer, c.Scope) {
		t.Fatal("peer review lost original scope or target")
	}
}

func TestReplanCaseOnlyForJustCreatedSkill(t *testing.T) {
	a := Change{Kind: "add", Text: "- Track the original job.", Scope: "jobs", Reason: "new attempt", Quote: proof}
	b := a
	b.Text = "- One job retried twice."
	c := exampleCase("multiple attempts")
	first, _ := json.Marshal(map[string]any{"proposals": []Proposal{{Action: "create", SkillName: "trace", Description: "Job tracing", Changes: []Change{b, a}}}})
	const decision = `{"repairs":[{"id":1,"decision":"replan","reason":"keep this incident in a Case"},{"id":2,"decision":"keep"}]}`
	for _, caseOnly := range []bool{true, false} {
		more := Proposal{Action: "merge", SkillName: "trace", Example: &c}
		if !caseOnly {
			b.Text = "- Verify the attempt history."
			more.Changes = []Change{b}
			more.Example = nil
		}
		supplement, _ := json.Marshal(map[string]any{"proposals": []Proposal{more}})
		m := &stubProvider{replies: []string{initialTask, string(first), decision, noGaps, string(supplement), keepOne}}
		ps, _, err := DistillBatch(t.Context(), m, sampleReq(), nil, "", Context, ReviewOptions{ReviewChanges: true, MaxCases: 1})
		if err != nil || len(ps) == 0 {
			t.Fatal(ps, err)
		}
		var state *Review
		for i := len(ps) - 1; i >= 0; i-- {
			state, _ = Combine(state, pendingTurn(1, ps[i]))
		}
		p := state.Candidate
		if caseOnly {
			if len(ps) != 1 || p.MarkdownBody != a.Text || p.memory.Edit == nil || p.memory.Edit.Title != c.Title {
				t.Fatal("lost case-only supplement", p)
			}
		} else if len(p.notes) != 2 || len(p.Checks) != 2 || p.Checks[1].State != "verified" || !strings.Contains(p.MarkdownBody, b.Text) {
			t.Fatal("lost evidence after combining", p)
		}
		root := t.TempDir()
		saveVersion(t, root, "", p, 1)
		ss, err := skill.Discover(".", root)
		if err != nil || len(ss) != 1 || (len(Cases(root, ss[0])) == 1) != caseOnly {
			t.Fatal("unexpected saved cases", err)
		}
	}
}

func TestReplanKeepsReadPages(t *testing.T) {
	root := t.TempDir()
	pr := initial()
	pr.MarkdownBody = "# trace\n" + strings.Repeat("a", 7000) + "\n# Other\n" + strings.Repeat("b", 7000) + "\n- Retain original exceptions.\n" + correction.Target + "\n" + strings.Repeat("c", 7000)
	saveVersion(t, root, "", pr, 1)
	ss, _ := skill.Discover(".", root)
	first, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: []Change{correction}})
	m := &stubProvider{replies: []string{initialTask, `{"proposals":[{"action":"read_more","skill_name":"trace","pages":[2]}]}`, string(first), `{"repairs":[{"id":1,"decision":"replan","reason":"revisit exception"}]}`, noGaps, `{"proposals":[` + string(first) + `]}`, keepOne}}
	ps, _, err := DistillBatch(t.Context(), m, sampleReq(), ss, "trace", Context, ReviewOptions{ReviewChanges: true})
	if err != nil || len(ps) != 1 || ps[0].Blocked != "" || len(m.reqs) != 7 {
		t.Fatal(ps, err, len(m.reqs))
	}
	for _, i := range []int{3, 5, 6} {
		a := m.reqs[i].Messages
		prompt := a[len(a)-1].Content
		if !strings.Contains(prompt, "Retain original exceptions.") || strings.Contains(prompt, strings.Repeat("c", 7000)) {
			t.Fatal("incorrect pages", i)
		}
	}
}

func TestReviewComparisonsBoundedAndDistinct(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("check")}
	h = append(h, tracePair("lookup", "{}", "ambiguous phrase in A, ambiguous phrase in B", false)...)
	h = append(h, tracePair("lookup", "{}", "left observation"+strings.Repeat("x", 500)+"right observation", false)...)
	quotes := []string{"ambiguous phrase", "left observation", "right observation"}
	for i := 0; i < 100; i++ {
		q := fmt.Sprintf("entry-%04d", i)
		h = append(h, tracePair("lookup", "{}", q+strings.Repeat("x", 300), false)...)
		quotes = append(quotes, q)
	}
	v := (ReviewOptions{}).comparisonContext(h, quotes)
	if strings.Contains(v, "ambiguous phrase") || !strings.Contains(v, "left observation") || !strings.Contains(v, "right observation") || !strings.Contains(v, "comparisons omitted") || len(v) > pageRunes+maxSnippetRunes {
		t.Fatal("missing or excessive comparisons", len(v))
	}
}
