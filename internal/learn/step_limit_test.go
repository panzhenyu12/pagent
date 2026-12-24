package learn

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestStepLimitIntermediateEvidence(t *testing.T) {
	history := []provider.Message{provider.NewUserMessage("previous task")}
	history = append(history, tracePair("logs", "{}", "old incident", false)...)
	history = append(history, provider.NewUserMessage("trace the queue"))
	history = append(history, tracePair("read_skill", `{"name":"trace"}`, "old manual", false)...)
	history = append(history, tracePair("logs", "{}", "lookup job_id found retry=2; queue is active", false)...)
	history = append(history, tracePair("exec", "{}", "exit_code: 1\ninvalid filter", false)...)
	history = append(history, tracePair("lookup", "{}", "invalid column", true)...)
	history = append(history, provider.NewUserMessage("runtime reminder"), provider.Message{Role: provider.RoleAssistant, Content: "forced answer"})
	base := provider.TurnRequest{Messages: history, SystemPrompt: "stable", Tools: []provider.ToolSpec{{Name: "logs"}}, ThinkingLevel: provider.ThinkingMedium}
	raw := Proposal{SkillName: "trace", Description: "Trace jobs", Topic: "ops", MarkdownBody: "Everything succeeded", Summary: "All done", AbstractCase: &LearnedCase{Pattern: "succeeded"}, Effects: json.RawMessage(`[{"id":1,"verdict":"helpful"}]`)}
	add := func(kind, text, quote string) {
		raw.Changes = append(raw.Changes, Change{Kind: kind, Scope: "queue", Text: text, Quote: quote})
	}
	add("method", "Check retry count by job_id.", "lookup job_id found retry=2")
	add("pitfall", "Check filter syntax before filtering.", "invalid filter")
	add("ruled_out", "A live queue rules out suspension at lookup time.", "queue is active")
	add("method", "Task completed", "queue is active")
	add("method", "已成功修复", "queue is active")
	add("method", "invalid", "invalid filter")
	add("ruled_out", "invalid", "invalid column")
	add("add", "invalid", "queue is active")
	for _, q := range []string{"forced answer", "runtime reminder", "trace the queue", "old incident", "old manual", "invented", "exit_code: 1"} {
		add("pitfall", "invalid", q)
	}
	for _, action := range []string{"create", "merge"} {
		root := t.TempDir()
		var existing []skill.Skill
		if action == "merge" {
			saveVersion(t, root, "", initial(), 1)
			var err error
			existing, err = skill.Discover(".", root)
			if err != nil {
				t.Fatal(err)
			}
		}
		raw.Action = action
		data, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []Mode{Context, Independent} {
			m := &stubProvider{reply: string(data)}
			opt := ReviewOptions{StepLimited: true, Automatic: true, Synthetic: map[int]bool{len(history) - 2: true}, OnEffects: func([]Effect, []MethodPath) { t.Fatal("credited an incomplete task") }}
			p, _, err := DistillWithOptions(t.Context(), m, base, existing, "trace", mode, opt)
			if err != nil {
				t.Fatal(err)
			}
			if p.Action != action || p.Blocked != "" || p.Summary != "" || p.AbstractCase != nil || p.Effects != nil || len(p.notes) != 3 || !strings.HasSuffix(p.source, "/step-limit") {
				t.Fatalf("%s %s %+v", action, mode, p)
			}
			for _, kind := range []string{"method", "pitfall", "ruled_out"} {
				if strings.Count(p.MarkdownBody, "["+kind+" · queue]") != 1 {
					t.Fatal(p.MarkdownBody)
				}
			}
			if strings.Contains(p.MarkdownBody, "invalid") || strings.Contains(p.MarkdownBody, "succeeded") || (action == "merge" && !strings.Contains(p.MarkdownBody, before)) {
				t.Fatal(p.MarkdownBody)
			}
			req := m.reqs[0]
			if len(m.reqs) != 1 || req.ThinkingLevel != base.ThinkingLevel {
				t.Fatal("unexpected request")
			}
			if mode == Context && (!reflect.DeepEqual(req.Messages[:len(history)], history) || req.SystemPrompt != base.SystemPrompt || !reflect.DeepEqual(req.Tools, base.Tools) || !strings.Contains(req.Messages[len(history)].Content, stepPrompt)) {
				t.Fatal("prefix changed")
			}
			if mode == Independent && (req.SystemPrompt != stepPrompt || len(req.Messages) != 1) {
				t.Fatal("independent prompt")
			}
		}
	}
}

func TestStepLimitNoUsableEvidence(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("check")}
	h = append(h, tracePair("logs", "{}", `{"error":"user_denied"}`, true)...)
	h = append(h, tracePair("read_skill", "{}", "manual text", false)...)
	h = append(h, tracePair("read_artifact", `{"artifact_id":"old"}`, "prior output", false)...)
	h = append(h, tracePair("logs", "{}", "mismatched", false)...)
	h[len(h)-1].ToolResults[0].CallID = "other"
	if HasStepEvidence(h) {
		t.Fatal("unusable evidence")
	}
	m := &stubProvider{reply: `{"action":"create","skill_name":"trace","markdown_body":"success"}`}
	for i := 0; i < 2; i++ {
		p, _, err := DistillWithOptions(t.Context(), m, provider.TurnRequest{Messages: h}, nil, "", Context, ReviewOptions{StepLimited: true})
		if err != nil || p.Action != "skip" || len(m.reqs) != i {
			t.Fatal(err, p, len(m.reqs))
		}
		h = append(h, tracePair("logs", "{}", "a real observation", false)...)
	}
}

func TestStepLimitClippedFailureAndEcho(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("check queue")}
	h = append(h, tracePair("exec", `{"command":"lookup argument_echo"}`, "[output truncated: total 300 lines, 50000 bytes | saved as artifact_id=\"a1\"]\n--- HEAD PREVIEW ---\nexit_code: 1\nbad column\n\n--- TAIL PREVIEW ---\nlast line", false)...)
	h = append(h, tracePair("read_artifact", `{"artifact_id":"a1"}`, "[artifact a1 | lines 21-21 of 300]\n21: unknown filter argument_echo", false)...)
	opts := ReviewOptions{observations: stepObservations(h, 0)}
	for _, q := range []string{"unknown filter", "bad column"} {
		if opts.stepEvidence(Change{Quote: q, Reason: "method"}) != "" || opts.stepEvidence(Change{Quote: q, Reason: "pitfall"}) == "" {
			t.Fatal(q)
		}
	}
	for _, q := range []string{"argument_echo", "lines 21-21", "saved as artifact", "exit_code: 1"} {
		if opts.stepEvidence(Change{Quote: q, Reason: "pitfall"}) != "" {
			t.Fatal(q)
		}
	}
}
