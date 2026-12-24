package learn

import (
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestGuideReusesOperationalSources(t *testing.T) {
	root := t.TempDir()
	a := initial()
	line := "- Only after approval, run `queue --attempt=3` and inspect `result.seq`."
	code := "~~~sh\n# keep the heading and blank line\n\nqueue --clock\n~~~"
	a.MarkdownBody = "# Queue\n\n" + line + "\n\n- Wait 30 seconds.\n\n" + code + "\n\n- Never assume clocks agree."
	saveVersion(t, root, "", a, 1)
	ss, _ := skill.Discover(".", root)
	const rewrite = `{"action":"merge","markdown_body":"Use the clock checks before correlating attempts.","layout":[{"method":"Attempts","blocks":[1,2]},{"method":"Clock","blocks":[1,3,4],"keep":[4]}]}`
	m := &stubProvider{replies: []string{rewrite, auditPass}}
	p, _, err := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{Organize: true, Target: "trace"})
	if err != nil {
		t.Fatal(err)
	}
	guide, refs := skill.SplitReferences(p.Body())
	if len(refs) != 2 || !strings.Contains(guide, "correlating") || strings.Contains(guide, "result.seq") || !strings.Contains(refs[0].Text, line) || !strings.Contains(refs[1].Text, code) || !strings.Contains(refs[1].Text, "Never assume") {
		t.Fatal(guide, refs)
	}
	if strings.Count(p.Body(), line) != 1 || strings.Count(m.reqs[1].Messages[0].Content, line) != 1 || !strings.Contains(m.reqs[1].Messages[0].Content, "Clock also uses topics [1]") {
		t.Fatal("repeated a shared operation or lost its reference")
	}
	saveVersion(t, root, "", p, 2)
	// Explicitly retained prose remains operational on the next review.
	m = &stubProvider{replies: []string{`{"action":"merge","markdown_body":"Confirm clocks before correlating attempts.","layout":[{"method":"Runbook","blocks":[1,2,3,4,5]}]}`, auditPass}}
	q, _, err := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{Organize: true, Target: "trace"})
	if err != nil || !strings.Contains(q.Body(), "Never assume") || strings.Count(q.Body(), line) != 1 || strings.Count(q.Body(), "<!-- pagent:references -->") != 1 {
		t.Fatal(err, q)
	}
}

func TestRepairAuditKeepsCrossTopicEvidence(t *testing.T) {
	root := t.TempDir()
	a := initial()
	unrelated := "- Independent reporting procedure " + strings.Repeat("with examples ", 100) + "end."
	a.MarkdownBody += "\n" + unrelated
	saveVersion(t, root, "", a, 1)
	ss, _ := skill.Discover(".", root)
	model := &stubProvider{replies: []string{strings.Replace(synthesis, "[1,2]", "[1,2,3]", 1), restoreUTC, auditPass}}
	p, _, err := DistillWithOptions(t.Context(), model, sampleReq(), ss, "", Context, ReviewOptions{Organize: true, Target: "trace", MaxCases: 1})
	if err != nil {
		t.Fatal(err)
	}
	full, recheck := model.reqs[1].Messages[0].Content, model.reqs[2].Messages[0].Content
	if !strings.Contains(full, unrelated) || !strings.Contains(recheck, unrelated) || !strings.Contains(recheck, p.Body()) || strings.Count(recheck, unrelated) != 1 {
		t.Fatal("recheck lost cross-topic evidence or duplicated source material")
	}
}

func TestDuplicateHistoricalCaseDoesNotRestartSynthesis(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	saveVersion(t, root, "", distillCase(t, root, exampleCase("Clock drift"), 1), 2)
	ss, _ := skill.Discover(".", root)
	m := &stubProvider{replies: []string{synthesis, auditPass}}
	p, _, err := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{Organize: true, Target: "trace", MaxCases: 1})
	if err != nil || len(m.reqs) != 2 || len(p.memory.Derived) != 0 || !strings.Contains(FormatPreview(p, ""), "existing case retained") {
		t.Fatal(err, p)
	}
	saveVersion(t, root, "", p, 3)
	if got := Cases(root, ss[0]); len(got) != 1 || got[0].Turn != exampleCase("Clock drift").Turn {
		t.Fatal(got)
	}
}

func TestAuditCanCorrectNewSourcesWithoutLooping(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	other := `{"verdict":"repair","issues":[{"block":1,"reason":"scope","find":"for retries","replace":"for all retries"}]}`
	for _, tt := range []struct {
		next string
		ok   bool
	}{{other, true}, {restoreUTC, false}} {
		m := &stubProvider{replies: []string{synthesis, restoreUTC, tt.next, auditPass}}
		p, _, err := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{Organize: true, Target: "trace", MaxCases: 1})
		if tt.ok {
			if err != nil || len(m.reqs) != 4 || !strings.Contains(p.Body(), "UTC timestamps and attempt ID for all retries") {
				t.Fatal(err, p)
			}
		} else if err == nil || len(m.reqs) != 3 || !strings.Contains(err.Error(), "unresolved issues") {
			t.Fatal(err, p)
		}
	}
}
