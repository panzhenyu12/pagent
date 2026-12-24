package learn

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func exampleCase(title string) Case {
	return Case{Title: title, Clue: title + " stalled", Turn: "same job, two attempts", Check: "compare stable keys", Except: "check clock skew first", Quote: proof}
}
func sampleReq() provider.TurnRequest {
	h := append([]provider.Message{provider.NewUserMessage("trace")}, tracePair("logs", "{}", proof, false)...)
	return provider.TurnRequest{SystemPrompt: "cached", Messages: h, ThinkingLevel: provider.ThinkingMedium, Tools: []provider.ToolSpec{{Name: "logs"}}}
}
func distillCase(t *testing.T, root string, c Case, max int) *Proposal {
	t.Helper()
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(Proposal{SkillName: "trace", Action: "merge", Example: &c})
	m := &stubProvider{reply: string(data)}
	p, _, err := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{Automatic: true, MaxCases: max})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func TestPrivateCaseLifecycle(t *testing.T) {
	root, cases := t.TempDir(), t.TempDir()
	old := saveVersion(t, root, cases, initial(), 1)
	ss, _ := skill.Discover(".", root)
	active := func() []Case { return Cases(root, ss[0]) }
	a := exampleCase("worker")
	p := distillCase(t, root, a, 1)
	if len(active()) != 0 || p.Example != nil || !strings.Contains(FormatPreview(p, ""), a.Turn) {
		t.Fatal("missing preview or premature write")
	}
	q := pendingTurn(1, p)
	f, _ := NewReviewFile(root, root, "one")
	if err := f.Save(&q); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.path)
	if strings.Contains(string(raw), proof) {
		t.Fatal("quote in checkpoint")
	}
	restored, err := f.Load()
	if err != nil || !p.SameDraft(restored.Candidate) {
		t.Fatal(err)
	}
	saveVersion(t, root, cases, restored.Candidate, 2)
	if strings.Contains(readVersion(t, old.SkillPath), a.Turn) || strings.Contains(readVersion(t, old.CasePath), a.Turn) {
		t.Fatal("case leaked")
	}
	if got := active(); len(got) != 1 || got[0].Quote != "" || got[0].Evidence == "" || strings.Contains(CaseHint(got), a.Turn) {
		t.Fatal(got)
	}
	if distillCase(t, root, a, 1).Action != "skip" || distillCase(t, root, exampleCase("other"), 1).Action != "skip" {
		t.Fatal("repetition or implicit eviction")
	}
	b := exampleCase("pipeline")
	b.Replace = a.Title
	saveVersion(t, root, cases, distillCase(t, root, b, 1), 3)
	if got := active(); len(got) != 1 || got[0].Title != b.Title {
		t.Fatal(got)
	}
	for i, v := range []int{2, 0, 1} {
		p, err := PlanRestore(root, cases, "trace", v)
		if err != nil {
			t.Fatal(err)
		}
		saveVersion(t, root, cases, p, i+4)
		if (len(active()) == 1) != (v == 2) {
			t.Fatal("case version mismatch", v)
		}
	}
}
func TestCaseBatchAndGrounding(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	a := pendingTurn(1, distillCase(t, root, exampleCase("worker"), 2))
	b := pendingTurn(2, distillCase(t, root, exampleCase("queue"), 2))
	q, _ := Combine(&a, b)
	if q.Candidate.Blocked != "" || len(q.Candidate.memory.Cases) != 2 || len(q.References()) != 2 {
		t.Fatal("lost pending examples", q)
	}
	third := pendingTurn(3, distillCase(t, root, exampleCase("overflow"), 2))
	q, _ = Combine(q, third)
	if len(q.References()) != 2 || len(q.Candidate.memory.Cases) != 2 {
		t.Fatal("credited an unretained case")
	}
	saveVersion(t, root, "", q.Candidate, 2)
	ss, _ := skill.Discover(".", root)
	cs := Cases(root, ss[0])
	if text, e := RecallCase(cs, "queue"); e != nil || !strings.Contains(text, "queue") || strings.Contains(text, "worker") {
		t.Fatal(e, text)
	}
	if _, e := RecallCase(cs, "clock"); e == nil {
		t.Fatal("match without cue")
	}
	for _, tool := range []string{"read_skill", "read_case", "logs"} {
		req := sampleReq()
		req.Messages = append(req.Messages, provider.NewUserMessage("again"))
		req.Messages = append(req.Messages, tracePair(tool, "{}", proof, tool == "logs")...)
		c := exampleCase("failed")
		p := Proposal{Example: &c}
		p.selectCase(nil, req.Messages, ReviewOptions{MaxCases: 2})
		if len(p.memory.Cases) > 0 {
			t.Fatal("credited old, failed or recalled evidence", tool)
		}
	}
}

const auditPass = `{"verdict":"pass","issues":[]}`

func TestFullReview(t *testing.T) {
	root := t.TempDir()
	a := initial()
	a.MarkdownBody = "# Queue\n\n- Always check the queue first.\n\n- Keep the exception.\n\n- Check the queue before starting.\n\n- Key by attempt."
	saveVersion(t, root, "", a, 1)
	ss, _ := skill.Discover(".", root)
	opts := ReviewOptions{Organize: true, Target: "trace"}
	req := sampleReq()
	plan := `{"action":"merge","summary":"deduplicate and reorder","markdown_body":"- Keep the exception.\n\n- Check the queue first.","layout":[{"blocks":[2],"method":"keep exception"},{"blocks":[1,3],"method":"check queue"},{"blocks":[4],"retire":true,"reason":"unstable","quote":"a single job emitted two attempt IDs"}]}`
	m := &stubProvider{replies: []string{plan, auditPass}}
	p, _, err := DistillWithOptions(t.Context(), m, req, ss, "", Context, opts)
	if err != nil || len(m.reqs) != 2 || p.Body() != "# Queue\n\n- Keep the exception.\n\n- Check the queue first." || strings.Contains(FormatPreview(p, ""), proof) {
		t.Fatal(err, p)
	}
	sent := m.reqs[0]
	if !reflect.DeepEqual(req.Messages, sent.Messages[:len(req.Messages)]) || !reflect.DeepEqual(req.Tools, sent.Tools) || sent.SystemPrompt != req.SystemPrompt || sent.ThinkingLevel != req.ThinkingLevel {
		t.Fatal("changed prefix")
	}
	if !strings.Contains(sent.Messages[len(req.Messages)].Content, "[4]") {
		t.Fatal("missing full review")
	}
	for _, bad := range []string{strings.Replace(plan, "[1,3]", "[1]", 1), strings.Replace(plan, "[1,3]", "[1,1]", 1), strings.Replace(plan, proof, "not verified", 1)} {
		if _, _, err := DistillWithOptions(t.Context(), &stubProvider{reply: bad}, req, ss, "", Context, opts); err == nil {
			t.Fatal("invalid plan")
		}
	}
	retry := &stubProvider{replies: []string{strings.Replace(plan, "[1,3]", "[1]", 1), plan, auditPass}}
	fixed, _, err := DistillWithOptions(t.Context(), retry, req, ss, "", Context, opts)
	if err != nil || fixed.Body() != p.Body() || len(retry.reqs) != 3 {
		t.Fatal("layout retry", err)
	}
	saved := saveVersion(t, root, "", p, 2)
	if stripFrontmatter(readVersion(t, saved.SkillPath)) != p.Body() {
		t.Fatal("approved body differs")
	}
}
func TestScheduledReviewKeepsVerifiedPatch(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	raw, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: []Change{correction}})
	for _, n := range []int{0, 1, 3} {
		m := &stubProvider{replies: []string{string(raw), `{"action":"merge","layout":[{"blocks":[1]}]}`}}
		p, _, e := DistillWithOptions(t.Context(), m, sampleReq(), ss, "", Context, ReviewOptions{Automatic: true, OrganizeEvery: n})
		if e != nil || !strings.Contains(p.Body(), correction.Text) || (len(m.reqs) == 3) != (n == 1) || (len(p.Warnings) > 0) != (n == 1) {
			t.Fatal(n, p, e)
		}
	}
}

func TestRetireCaseRequiresCurrentEvidence(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	saveVersion(t, root, "", distillCase(t, root, exampleCase("worker"), 1), 2)
	ss, _ := skill.Discover(".", root)
	plan := `{"action":"merge","markdown_body":"- Check UTC timestamps.\n- Use attempt ID for all retries.","layout":[{"method":"queue","blocks":[1,2]},{"case":"worker","retire":true,"reason":"changed","quote":"` + proof + `"}]}`
	opts := ReviewOptions{Target: "trace", Organize: true, MaxCases: 1}
	req := sampleReq()
	if _, _, e := DistillWithOptions(t.Context(), &stubProvider{replies: []string{plan, auditPass}}, provider.TurnRequest{}, ss, "", Context, opts); e == nil {
		t.Fatal("unverified removal")
	}
	m := &stubProvider{replies: []string{plan, auditPass}}
	p, _, e := DistillWithOptions(t.Context(), m, req, ss, "", Context, opts)
	if e != nil || !strings.Contains(FormatPreview(p, ""), "case worker") {
		t.Fatal(e, p)
	}
	saveVersion(t, root, "", p, 3)
	if len(Cases(root, ss[0])) != 0 {
		t.Fatal("still active")
	}
}
