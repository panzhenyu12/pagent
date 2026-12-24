package learn

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const initialTask = `{"goal":"reconcile reports","criteria":"account for each job","outcome":"some duplicates","lessons":["check transport"]}`
const noGaps = `{"missing":[]}`
const keepOne = `{"repairs":[{"id":1,"decision":"keep"}]}`

func TestTaskBeforeCatalogAndIndependentCoverage(t *testing.T) {
	root := t.TempDir()
	v := saveVersion(t, root, "", initial(), 1)
	raw := readVersion(t, v.SkillPath)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	history := []provider.Message{provider.NewUserMessage("reconcile reports")}
	history = append(history, tracePair("lookup", `{"job":"sample"}`, proof+"; export repeated a stable key", false)...)
	history = append(history, provider.Message{Role: provider.RoleAssistant, Content: "draft interpretation"})
	plan, _ := json.Marshal(map[string]any{"proposals": []Proposal{
		{Action: "create", SkillName: "reconcile", Description: "Reconcile reports", Changes: []Change{{Kind: "add", Scope: "repeated events", Reason: "verified", Text: "- Compare stable keys.", Quote: "export repeated a stable key"}}},
		{Action: "merge", SkillName: "trace", Changes: []Change{correction}},
	}})
	for _, mode := range []Mode{Context, Independent} {
		p := &stubProvider{replies: []string{initialTask, string(plan), keepOne, keepOne, noGaps}}
		req := provider.TurnRequest{SystemPrompt: "stable", Messages: history, Tools: []provider.ToolSpec{{Name: "lookup"}}, ThinkingLevel: provider.ThinkingMedium, MaxTokens: 7777, WebSearch: true}
		ps, u, err := DistillBatch(t.Context(), p, req, ss, "user focus", mode, ReviewOptions{ReviewChanges: true, Focus: "attribute trace only later"})
		if err != nil || len(ps) != 2 || len(p.reqs) != 5 || u.Output != 400 {
			t.Fatal(err, len(ps), len(p.reqs), u)
		}
		if ps[0].Action != "create" || ps[1].Action != "merge" || !strings.Contains(ps[1].MarkdownBody, correction.Text) || strings.Contains(ps[1].MarkdownBody, correction.Target) || readVersion(t, v.SkillPath) != raw {
			t.Fatal("unexpected edits or pre-approval write")
		}
		for i, r := range p.reqs {
			if r.ThinkingLevel != req.ThinkingLevel || r.MaxTokens != req.MaxTokens || r.WebSearch || r.OnDelta != nil {
				t.Fatal("runtime settings changed")
			}
			text := r.Messages[len(r.Messages)-1].Content
			if (i < 2 || i == 4) && mode == Context && (!reflect.DeepEqual(r.Messages[:len(r.Messages)-1], history) || !reflect.DeepEqual(req.Tools, r.Tools) || r.SystemPrompt != req.SystemPrompt) {
				t.Fatal("prefix changed")
			}
			if mode == Independent && (len(r.Messages) != 1 || len(r.Tools) > 0 || !r.DisableToolUse || (i < 2 || i == 4) && !strings.Contains(text, proof)) {
				t.Fatal("independent request lost original observations")
			}
			if (i == 0 || i == 4) && (strings.Contains(text, "Existing Skills") || strings.Contains(text, correction.Target) || strings.Contains(text, "attribute trace") || !strings.Contains(text, "user focus")) {
				t.Fatal("early destination bias", text)
			}
			if i == 4 && (!strings.Contains(text, coveragePrompt) || !strings.Contains(text, "Compare stable keys.") || !strings.Contains(text, correction.Text) || strings.Contains(text, "check transport")) {
				t.Fatal("coverage pass missed task")
			}
			if i == 1 && (!strings.Contains(text, "check transport") || !strings.Contains(text, correction.Target) || !strings.Contains(text, "attribute trace")) {
				t.Fatal("missing corrected task or reference", text)
			}
			if (i == 2 || i == 3) && !strings.Contains(text, "[Learn evidence review]") {
				t.Fatal("unreviewed candidate")
			}
		}
	}
}

func TestTaskReviewFailureAndEvidenceIsolation(t *testing.T) {
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("check transport")}}
	p := &stubProvider{replies: []string{initialTask, `{"proposals":[]}`, "{}", "{}"}}
	if ps, u, err := DistillBatch(t.Context(), p, req, nil, "", Context, ReviewOptions{}); err == nil || len(ps) != 0 || u.Output != 320 {
		t.Fatal("missing coverage review was accepted")
	}
	// A generated review, the system's focus and synthetic messages cannot prove a lesson.
	req.Messages = append(req.Messages, provider.NewUserMessage("compare stable keys"))
	const plan = `{"proposals":[{"action":"create","skill_name":"demo","description":"test","changes":[{"kind":"add","text":"- Inspect keys.","scope":"reports","reason":"matched","quote":"compare stable keys"}]}]}`
	p = &stubProvider{replies: []string{initialTask, plan, keepOne, noGaps}}
	ps, _, err := DistillBatch(t.Context(), p, req, nil, "", Context, ReviewOptions{ReviewChanges: true, Focus: "compare stable keys", Synthetic: map[int]bool{1: true}})
	if err != nil || len(ps) != 1 || ps[0].Action != "skip" {
		t.Fatal("promoted generated text", err, ps)
	}
}

func TestTaskReviewTargetAndEmptyDraft(t *testing.T) {
	p := &stubProvider{replies: []string{initialTask, `{"proposals":[],"skip_reason":"already covered"}`, noGaps}}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("review")}}
	ps, _, err := DistillBatch(t.Context(), p, req, nil, "", Context, ReviewOptions{})
	if err != nil || len(ps) != 1 || ps[0].SkipReason != "already covered" {
		t.Fatal(err, ps)
	}
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	p = &stubProvider{reply: `{"action":"merge","skill_name":"different"}`}
	if _, _, err = DistillBatch(t.Context(), p, req, ss, "", Context, ReviewOptions{Target: "trace"}); err == nil || len(p.reqs) != 1 || !strings.Contains(err.Error(), "target changed") {
		t.Fatal("lost scoped feedback", err)
	}
}

func TestCoverageCanRecoverMissingLessonEvenOnSkip(t *testing.T) {
	const found = `{"missing":["comparison over stable key"]}`
	const recovered = `{"proposals":[{"action":"create","skill_name":"compare","description":"Check keys","changes":[{"kind":"add","scope":"reports","text":"- Group by stable key.","reason":"duplicate","quote":"duplicate key observed"}]}]}`
	p := &stubProvider{replies: []string{initialTask, `{"proposals":[]}`, found, recovered, keepOne}}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("duplicate key observed")}}
	ps, _, err := DistillBatch(t.Context(), p, req, nil, "", Context, ReviewOptions{ReviewChanges: true})
	if err != nil || len(ps) != 1 || ps[0].SkillName != "compare" || len(p.reqs) != 5 || !strings.Contains(p.reqs[3].Messages[1].Content, "comparison over stable key") || !strings.Contains(p.reqs[4].Messages[1].Content, "[Learn evidence review]") {
		t.Fatal("missing independent verification of supplement", err, len(p.reqs))
	}
}

func TestCoverageSupplementForNewSkill(t *testing.T) {
	const plan = `{"proposals":[{"action":"create","skill_name":"compare","topic":"reports","description":"Compare reports","changes":[{"kind":"add","scope":"reports","text":"- Group by stable key.","reason":"duplicate","quote":"duplicate key observed"}]}]}`
	const supplement = `{"proposals":[{"action":"merge","skill_name":"compare","changes":[{"kind":"add","scope":"reports","text":"- Check pending rows.","reason":"delay","quote":"pending rows observed"}]}]}`
	p := &stubProvider{replies: []string{initialTask, plan, keepOne, `{"missing":["incomplete imports"]}`, supplement, keepOne}}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("duplicate key observed and pending rows observed")}}
	ps, _, err := DistillBatch(t.Context(), p, req, nil, "", Context, ReviewOptions{ReviewChanges: true})
	if err != nil || len(ps) != 2 || len(p.reqs) != 6 {
		t.Fatalf("lost supplement: %v (%d drafts, %d calls)", err, len(ps), len(p.reqs))
	}
	for _, r := range p.reqs[3:] {
		if !strings.Contains(r.Messages[len(r.Messages)-1].Content, "Group by stable key.") {
			t.Fatal("supplement reviewer cannot check for repeats")
		}
	}
	q, _ := Combine(&Review{State: "pending", Candidate: ps[0]}, Review{State: "pending", Candidate: ps[1]})
	if q.State != "pending" || len(q.More) != 0 || len(q.Candidate.Checks) != 2 || !strings.Contains(q.Candidate.MarkdownBody, "Check pending rows.") {
		t.Fatal("supplement not independently verified and merged")
	}
}

func TestTaskInterruptedKeepsEvidenceBoundary(t *testing.T) {
	history := []provider.Message{provider.NewUserMessage("check queue")}
	history = append(history, tracePair("logs", "{}", "queue has pending items", false)...)
	const plan = `{"proposals":[{"action":"create","skill_name":"compare","description":"Compare reports","changes":[{"kind":"method","scope":"reports","text":"Inspect pending count.","quote":"queue has pending items"},{"kind":"method","scope":"reports","text":"Accept import.","quote":"check queue"}]}]}`
	p := &stubProvider{replies: []string{initialTask, plan, noGaps}}
	ps, _, err := DistillBatch(t.Context(), p, provider.TurnRequest{Messages: history}, nil, "", Context, ReviewOptions{StepLimited: true, Automatic: true})
	if err != nil || len(ps) != 1 || !strings.Contains(ps[0].MarkdownBody, "Inspect pending count.") || strings.Contains(ps[0].MarkdownBody, "Accept import.") {
		t.Fatal("lost incomplete-task boundary", err)
	}
	for _, r := range p.reqs {
		if !strings.Contains(strings.ToLower(r.Messages[len(r.Messages)-1].Content), "interrupted") {
			t.Fatal("review lost interruption")
		}
	}
}
