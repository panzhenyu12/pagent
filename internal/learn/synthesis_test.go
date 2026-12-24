package learn

import (
	"os"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const synthesis = `<learn_meta>{"action":"merge","summary":"private editor rationale","layout":[
{"method":"establish comparable scope before correlating","blocks":[1,2]},
{"method":"time checks","blocks":[2]},
{"blocks":[2],"example":{"title":"Clock drift","clue":"timestamps disagree","turn":"zones differ","check":"compare offsets","except":"same timezone","quote":"Check UTC timestamps."}}
]}</learn_meta>
<learn_markdown>## Correlate comparable events
Check timestamps and attempt ID for retries.</learn_markdown>`

const restoreUTC = `{"verdict":"repair","issues":[{"block":2,"reason":"lost timezone","find":"Check timestamps","replace":"Check UTC timestamps"}]}`

func TestWholeBookSynthesis(t *testing.T) {
	root := t.TempDir()
	saved := saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	opts := ReviewOptions{Organize: true, Target: "trace", MaxCases: 1}
	req := sampleReq()
	req.MaxTokens = 512
	m := &stubProvider{replies: []string{synthesis, restoreUTC, auditPass}}
	p, u, e := DistillWithOptions(t.Context(), m, req, ss, "", Context, opts)
	if e != nil || len(m.reqs) != 3 || u.TotalInput() != 360 || u.Output != 240 {
		t.Fatal(e, len(m.reqs), u)
	}
	for _, r := range m.reqs[1:] {
		if r.SystemPrompt != "" || len(r.Messages) != 1 || len(r.Tools) != 0 || !r.DisableToolUse || r.WebSearch || r.ThinkingLevel != req.ThinkingLevel || r.MaxTokens != req.MaxTokens {
			t.Fatal("audit did not isolate history or preserve settings")
		}
		body := r.Messages[0].Content
		if strings.Contains(body, proof) || strings.Contains(body, "private editor rationale") || !strings.Contains(body, "Clock drift") || !strings.Contains(body, "Check UTC timestamps.") {
			t.Fatal("unexpected reviewer context")
		}
	}
	if !strings.HasPrefix(p.Body(), "# Queue\n\n## Correlate") || !strings.Contains(p.Body(), "Check UTC timestamps and") || !strings.HasSuffix(m.reqs[2].Messages[0].Content, p.Body()) || !strings.Contains(FormatPreview(p, ""), "lost timezone") {
		t.Fatal("did not review the final repair")
	}
	if len(Cases(root, ss[0])) != 0 || stripFrontmatter(readVersion(t, saved.SkillPath)) != before {
		t.Fatal("changed original before approval")
	}
	q := pendingTurn(1, p)
	q.Organize = true
	f, _ := NewReviewFile(root, root, "organize")
	if err := f.Save(&q); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.path)
	if strings.Contains(string(raw), `"quote"`) {
		t.Fatal("raw case evidence in checkpoint")
	}
	r, e := f.Load()
	if e != nil || !r.Candidate.SameDraft(p) {
		t.Fatal(e)
	}
	saveVersion(t, root, "", r.Candidate, 2)
	got := Cases(root, ss[0])
	if len(got) != 1 || got[0].Quote != "" || !strings.HasPrefix(got[0].Evidence, "historical blocks [2] #") || strings.Contains(p.Body(), got[0].Title) {
		t.Fatal(got)
	}
	undo, e := PlanRestore(root, "", "trace", 1)
	if e != nil {
		t.Fatal(e)
	}
	saveVersion(t, root, "", undo, 3)
	if len(Cases(root, ss[0])) != 0 || stripFrontmatter(readVersion(t, saved.SkillPath)) != before {
		t.Fatal("rollback did not restore both levels")
	}
}

func TestSynthesisRejectsUnverifiedDrafts(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	run := func(limit int, replies ...string) (*Proposal, error) {
		m := &stubProvider{replies: replies}
		p, _, e := DistillWithOptions(t.Context(), m, provider.TurnRequest{}, ss, "", Independent, ReviewOptions{Organize: true, Target: "trace", MaxCases: limit})
		return p, e
	}
	for _, bad := range []string{
		strings.Replace(synthesis, "Check UTC timestamps.", "invented source", 1),
		strings.Replace(synthesis, `"blocks":[2],"example"`, `"blocks":[1],"example"`, 1),
		strings.Replace(synthesis, `"blocks":[1,2]`, `"blocks":[2]`, 1),
		strings.Replace(synthesis, `"same timezone"`, `"sk-12345678901234567890"`, 1),
		strings.Replace(synthesis, `"blocks":[2]`, `"blocks":[2,2]`, 1),
	} {
		if _, e := run(1, bad); e == nil {
			t.Fatal("invalid provenance accepted")
		}
	}
	if _, e := run(0, synthesis); e == nil {
		t.Fatal("disabled cases")
	}
	for _, bad := range []string{
		`{"verdict":"pass"}`, `{"verdict":"reject","issues":[]}`, `not JSON`,
		strings.Replace(restoreUTC, "Check timestamps", "unknown text", 1),
		strings.Replace(restoreUTC, "Check UTC timestamps", "sk-12345678901234567890", 1),
		`{"verdict":"repair","issues":[{"block":1,"reason":"wrong","drop_case":"prior case"}]}`,
	} {
		if _, e := run(1, synthesis, bad, auditPass); e == nil {
			t.Fatal("invalid audit accepted", bad)
		}
	}
	if _, e := run(1, synthesis, restoreUTC, restoreUTC); e == nil {
		t.Fatal("unverified repair accepted")
	}
	p, e := run(1, synthesis, `{"verdict":"repair","issues":[{"block":2,"reason":"not supported","drop_case":"Clock drift"}]}`, auditPass)
	if e != nil || len(p.memory.Derived) != 0 || !strings.Contains(FormatPreview(p, ""), "withdrew Clock drift") {
		t.Fatal(e, p)
	}
}

func TestScheduledAuditFailurePreservesIncrement(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	patch := `{"action":"merge","skill_name":"trace","changes":[{"kind":"correct","target":"- Use attempt ID for all retries.","text":"- Use job ID across retries.","scope":"queue retries","reason":"attempt changes","quote":"` + proof + `"}]}`
	m := &stubProvider{replies: []string{patch, synthesis, restoreUTC, `{"verdict":"reject","issues":[]}`}}
	p, _, e := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{OrganizeEvery: 1, MaxCases: 1, Automatic: true})
	if e != nil || len(m.reqs) != 4 || p.Body() != p.MarkdownBody || !strings.Contains(p.Body(), correction.Text) || len(p.memory.Derived) > 0 || len(p.memory.Notes) > 0 || len(p.Warnings) == 0 {
		t.Fatal(e, p)
	}
}

func TestIndependentAuditRequiresProgressAndFinalPass(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	first := `{"verdict":"repair","issues":[
		{"block":1,"reason":"scope","find":"for retries","replace":"for all retries"},
		{"block":2,"reason":"unsupported case","drop_case":"Clock drift"}
	]}`
	for _, final := range []string{auditPass, restoreUTC} {
		model := &stubProvider{replies: []string{synthesis, first, restoreUTC, final}}
		p, _, err := DistillWithOptions(t.Context(), model, sampleReq(), ss, "", Context, ReviewOptions{Organize: true, Target: "trace", MaxCases: 1})
		if len(model.reqs) != 4 {
			t.Fatal("expected two repairs and final audit", len(model.reqs))
		}
		if final == auditPass {
			if err != nil || !strings.Contains(p.Body(), "Check UTC timestamps and attempt ID for all retries") || len(p.memory.Derived) != 0 {
				t.Fatal("missed reviewed changes", err, p)
			}
		} else if err == nil || p != nil {
			t.Fatal("unresolved losses accepted")
		}
	}
}
