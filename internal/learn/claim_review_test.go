package learn

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestReviewClaimsAgainstEvidence(t *testing.T) {
	root := t.TempDir()
	v := saveVersion(t, root, "", initial(), 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	old := readVersion(t, v.SkillPath)
	h := []provider.Message{provider.NewUserMessage("inspect the sample")}
	h = append(h, tracePair("lookup", `{"key":"catalogue"}`, "one edition found; binding differs", false)...)
	h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "entire collection verified"})
	var changes []Change
	for _, text := range []string{"Keep this check.", "Every edition is identical.", "Drop this.", "Wrong correction.", "Missing citation.", "Missing ID.", "Ambiguous ID."} {
		changes = append(changes, Change{Kind: "add", Scope: "catalogue", Text: "- " + text, Reason: "sample", Quote: "one edition found"})
	}
	changes[4].Quote = "unseen"
	proposal, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: changes, Summary: "untrusted summary"})
	const reply = `{"repairs":[
 {"id":2,"decision":"revise","text":"- Check binding for each edition.","scope":"edition","reason":"sample","quote":"binding differs"},
 {"id":1,"decision":"keep","text":"- Replace the original."},
 {"id":3,"decision":"drop"},
 {"id":4,"decision":"revise","text":"- Invented.","scope":"edition","reason":"sample","quote":"entire collection verified"},
 {"id":5,"decision":"revise","text":"- Record sample size.","scope":"sample","reason":"counted","quote":"one edition found"},
 {"id":7,"decision":"keep"},{"id":7,"decision":"drop"}]}`
	for _, mode := range []Mode{Context, Independent} {
		m := &stubProvider{replies: []string{string(proposal), reply}}
		req := provider.TurnRequest{Messages: h, ThinkingLevel: provider.ThinkingMedium, MaxTokens: 6731, SystemPrompt: "stable", Tools: []provider.ToolSpec{{Name: "lookup"}}}
		p, u, err := DistillWithOptions(t.Context(), m, req, ss, "trace", mode, ReviewOptions{ReviewChanges: true, Automatic: true, OnPartial: func(*Proposal, provider.NormalizedUsage) error { t.Fatal("unreviewed checkpoint"); return nil }})
		if err != nil || len(m.reqs) != 2 || u.Output != 160 {
			t.Fatal(err, len(m.reqs), u)
		}
		second := m.reqs[1]
		if second.ThinkingLevel != req.ThinkingLevel || second.MaxTokens != req.MaxTokens || second.OnDelta != nil || second.WebSearch {
			t.Fatal("generation settings changed")
		}
		if mode == Context && (!reflect.DeepEqual(second.Messages[:len(h)], h) || second.SystemPrompt != req.SystemPrompt || !reflect.DeepEqual(second.Tools, req.Tools)) {
			t.Fatal("lost prefix")
		}
		if mode == Independent && (second.SystemPrompt != "" || len(second.Messages) != 1 || !second.DisableToolUse || !strings.Contains(second.Messages[0].Content, "binding differs")) {
			t.Fatal("independent review lost evidence")
		}
		prompt := second.Messages[len(second.Messages)-1].Content
		if !strings.Contains(prompt, "[Learn evidence review]") || !strings.Contains(prompt, "Every edition") || !strings.Contains(prompt, "Missing citation.") || !strings.Contains(prompt, "argument values (excerpt): catalogue") || !strings.Contains(prompt, "returned context around quote:") {
			t.Fatal(prompt)
		}
		if len(p.Changes) != 3 || p.Changes[0] != changes[0] || p.Changes[1].Text != "- Check binding for each edition." || p.Changes[2].Text != "- Record sample size." || p.Summary != "" || p.Blocked != "" || len(p.notes) != 3 || !strings.Contains(p.CheckSummary(), "3/7 ready · 2 repaired") || readVersion(t, v.SkillPath) != old {
			t.Fatal(p)
		}
	}
}

func TestReviewClaimsUnavailableOrUnsupported(t *testing.T) {
	const reply = `{"action":"create","skill_name":"demo","description":"Library","changes":[{"kind":"add","scope":"sample","reason":"single observation","text":"- All copies are identical.","quote":"one edition found"}]}`
	for _, review := range []string{`{"repairs":[{"id":1,"decision":"drop"}]}`, "malformed"} {
		m := &stubProvider{replies: []string{reply, review}}
		p, _, err := DistillWithOptions(t.Context(), m, provider.TurnRequest{}, nil, "one edition found", Context, ReviewOptions{ReviewChanges: true})
		if review == "malformed" {
			if err == nil || p != nil {
				t.Fatal("review error became a candidate")
			}
		} else if err != nil || p.Action != "skip" || p.MarkdownBody != "" {
			t.Fatal(err, p)
		}
	}
}

func TestUnfinishedReviewCannotClaimSuccess(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("inspect")}
	h = append(h, tracePair("inspect", "{}", "independent observation", false)...)
	m := &stubProvider{replies: []string{`{"action":"create","skill_name":"demo","description":"Library","changes":[{"kind":"method","scope":"shelf","text":"Inspect the shelf.","quote":"independent observation"},{"kind":"method","scope":"edition","text":"Inspect copies.","quote":"independent observation"}]}`, `{"repairs":[{"id":1,"decision":"keep"},{"id":2,"decision":"revise","scope":"edition","text":"All problems solved","quote":"independent observation"}]}`}}
	p, _, err := DistillWithOptions(t.Context(), m, provider.TurnRequest{Messages: h}, nil, "", Context, ReviewOptions{ReviewChanges: true, StepLimited: true})
	if err != nil || p.Action != "create" || !strings.Contains(p.MarkdownBody, "[method · shelf]") || strings.Contains(p.MarkdownBody, "solved") {
		t.Fatal(err, p)
	}
}

func TestCompactReviewOmitsPriorConclusions(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("borrow a book")}
	h = append(h, tracePair("lookup", `{"key":"catalogue"}`, "only one available copy on shelf", false)...)
	h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "discarded-conclusion-marker"})
	m := &stubProvider{replies: []string{`{"action":"create","skill_name":"demo","description":"Library","changes":[{"kind":"add","scope":"check availability","reason":"example","text":"- Check edition.","quote":"available copy"}]}`, `{"repairs":[{"id":1,"decision":"revise","scope":"shelf","text":"- Check the shelf.","reason":"copy found","quote":"@source"}]}`}}
	req := provider.TurnRequest{Messages: h, ThinkingLevel: provider.ThinkingMedium, MaxTokens: 6731, SystemPrompt: "original", Tools: []provider.ToolSpec{{Name: "lookup"}}}
	p, _, err := DistillWithOptions(t.Context(), m, req, nil, "", Context, ReviewOptions{ReviewChanges: true})
	if err != nil || len(m.reqs) != 2 || p.MarkdownBody != "- Check the shelf." {
		t.Fatal(p, err)
	}
	review := m.reqs[1]
	if len(review.Messages) != 1 || review.SystemPrompt != "" || len(review.Tools) != 0 || !review.DisableToolUse || review.ThinkingLevel != req.ThinkingLevel || review.MaxTokens != req.MaxTokens {
		t.Fatal("review not independent")
	}
	text := review.Messages[0].Content
	if strings.Contains(text, "discarded-conclusion-marker") || !strings.Contains(text, "catalogue") || !strings.Contains(text, "only one available copy on shelf") {
		t.Fatal(text)
	}
}
