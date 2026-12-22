package learn

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestReviewReadsOnlyRequestedPages(t *testing.T) {
	root := t.TempDir()
	p := initial()
	// Each long line occupies its own page, so the target is on page three.
	p.MarkdownBody = "# First\n- trace\n" + strings.Repeat("a", 7000) + "\n" + strings.Repeat("b", 7000) + "\n# Other\n" + strings.Repeat("c", 7000) + "\n" + correction.Target + "\n" + strings.Repeat("d", 7000)
	saveVersion(t, root, "", p, 1)
	persisted := p.MarkdownBody
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	patch, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: []Change{correction}})
	read := `{"action":"read_more","skill_name":"trace","pages":[3]}`
	run := func(replies ...string) (*stubProvider, *Proposal, error) {
		stub := &stubProvider{replies: replies}
		req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage(proof)}}
		prop, u, err := Distill(t.Context(), stub, req, skills, "trace", Context)
		if u.Output != 80*len(stub.reqs) {
			t.Fatal("missed page usage", u)
		}
		return stub, prop, err
	}
	stub, prop, err := run(read, string(patch))
	if err != nil || prop.Blocked != "" || len(stub.reqs) != 2 || !strings.HasSuffix(prop.MarkdownBody, strings.Repeat("d", 7000)) || !strings.Contains(prop.MarkdownBody, correction.Text) {
		t.Fatal("paged edit", err)
	}
	first, second := stub.reqs[0].Messages[1].Content, stub.reqs[1].Messages[1].Content
	if strings.Contains(first, correction.Target) || !strings.HasPrefix(second, first) || !strings.Contains(second, correction.Target) || strings.Contains(second, strings.Repeat("d", 7000)) {
		t.Fatal("incorrect page supplied")
	}
	if _, p, err := run(string(patch)); err != nil || p.Blocked == "" || p.MarkdownBody != strings.TrimSpace(persisted) {
		t.Fatal("unread edit not quarantined", err)
	}
	for _, replies := range [][]string{{read, read}, {strings.Replace(read, "trace", "unknown", 1)}, {strings.Replace(read, "[3]", "[0]", 1)}, {read, strings.Replace(read, "[3]", "[2]", 1), strings.Replace(read, "[3]", "[4]", 1)}} {
		if _, _, err := run(replies...); err == nil {
			t.Fatal("unread edit or unbounded read accepted", replies)
		}
	}
}

func TestConsolidateReviewAndRollback(t *testing.T) {
	root := t.TempDir()
	p := initial()
	a, b := "- For retries inspect the job ID.", "- On a retry, compare job IDs across attempts."
	p.MarkdownBody = "# Queue\n" + a + "\n" + b + "\n- Except for legacy workers, retain UTC."
	first := saveVersion(t, root, "", p, 1)
	old := readVersion(t, first.SkillPath)
	c := Change{Kind: "consolidate", Target: a, Also: b, Text: "- Compare job IDs across retries.", Quote: proof, Reason: "attempts differ", Scope: "retries"}
	prop := patchProposal(t, root, Context, true, c)
	if prop.Blocked != "" || prop.LinesRemoved != 2 || prop.LinesAdded != 1 || !strings.Contains(prop.MarkdownBody, "Except for legacy") || readVersion(t, first.SkillPath) != old {
		t.Fatal("unsafe consolidation", prop.Blocked)
	}
	saveVersion(t, root, "", prop, 2)
	restore, err := PlanRestore(root, "", "trace", 1)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", restore, 3)
	if readVersion(t, first.SkillPath) != old {
		t.Fatal("rollback lost original")
	}
	for _, change := range []func(*Change){
		func(x *Change) { x.Also = "- Except for legacy workers, retain UTC." },
		func(x *Change) { x.Text += strings.Repeat("x", 90) },
		func(x *Change) { x.Quote = "not supported" },
	} {
		bad := c
		change(&bad)
		if p := patchProposal(t, root, Context, true, bad); p.Blocked == "" {
			t.Fatal("unsafe consolidation accepted")
		}
	}
}

func TestMixedMetadataEnvelope(t *testing.T) {
	s := `{"action":"merge","skill_name":"trace","changes":[{"kind":"add","text":"check queue"}]}</learn_meta><learn_markdown></learn_markdown><learn_case>{}</learn_case>`
	if p, err := parseProposalResponse(s); err != nil || len(p.Changes) != 1 {
		t.Fatal(p, err)
	}
	if _, err := parseProposalResponse(`{"action":"skip"}` + s); err == nil {
		t.Fatal("ambiguous response")
	}
}
