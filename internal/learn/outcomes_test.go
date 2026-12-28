package learn

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const outcomeRule = "- A completed batch always leaves the queue empty."
const testOutcome = `{"test":1,"verdict":"challenges","claim":"always leaves the queue empty","quote":"remaining items: 14"}`

func laterResult(t *testing.T, previous bool) ([]provider.Message, []skill.Skill) {
	t.Helper()
	root := t.TempDir()
	p := initial()
	p.MarkdownBody = outcomeRule
	v := saveVersion(t, root, "", p, 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	h := []provider.Message{provider.NewUserMessage("check inventory")}
	h = append(h, tracePair("read_skill", `{"name":"trace"}`, "# Revision: "+v.Revision+"\n"+outcomeRule, false)...)
	h = append(h, tracePair("mcp__check", `{"key":"batch-omega","skill_use":"trace|A completed batch always leaves the queue empty."}`, "process completed", false)...)
	if previous {
		h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "Processed, counts pending."}, provider.NewUserMessage("check totals"))
	}
	h = append(h, tracePair("mcp__totals", `{"key":"batch-omega"}`, "remaining items: 14", false)...)
	return append(h, provider.Message{Role: provider.RoleAssistant, Content: "Some work remains."}), ss
}

func TestLaterOutcomeEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]provider.Message)
	}{
		{"original user echo", func(h []provider.Message) { h[0].Content = "remaining items: 14" }},
		{"earlier observation", func(h []provider.Message) { h[4].ToolResults[0].Content = "remaining items: 14" }},
		{"later argument echo", func(h []provider.Message) {
			h[5].ToolCalls[0].Arguments = json.RawMessage(`{"key":"batch-omega remaining items: 14"}`)
		}},
		{"unrelated result", func(h []provider.Message) { h[5].ToolCalls[0].Arguments = json.RawMessage(`{"key":"batch-theta"}`) }},
		{"unpaired", func(h []provider.Message) { h[6].ToolResults[0].CallID = "orphan" }},
		{"duplicate", func(h []provider.Message) { h[6].ToolResults = append(h[6].ToolResults, h[6].ToolResults[0]) }},
		{"hidden result", func(h []provider.Message) {
			h[6].ToolResults[0].Content = "Bearer " + strings.Repeat("x", 30) + " remaining items: 14"
		}},
		{"approval refused", func(h []provider.Message) {
			h[6].ToolResults[0].Content = `{"error":"user_denied","message":"remaining items: 14"}`
			h[6].ToolResults[0].IsError = true
		}},
		{"same batch", func(h []provider.Message) {
			h[5].ToolCalls[0].ID = "second"
			h[6].ToolResults[0].CallID = "second"
			h[3].ToolCalls = append(h[3].ToolCalls, h[5].ToolCalls...)
			h[4].ToolResults = append(h[4].ToolResults, h[6].ToolResults...)
			h[5], h[6] = provider.Message{}, provider.Message{}
		}},
		{"revision changed", func(h []provider.Message) {
			h[2].ToolResults[0].Content = "# Revision: 0123456789abcdef\n" + outcomeRule
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ss := laterResult(t, false)
			tc.mutate(h)
			cs, _ := traceCandidates(h, nil, ss)
			opts := ReviewOptions{observations: stepObservations(h, 0)}
			tests, _ := opts.outcomeTests(h, cs, ss, nil)
			if got := opts.outcomes(h, tests, []byte("["+testOutcome+"]")); len(got) > 0 {
				t.Fatal(got)
			}
		})
	}
}

func TestFollowupInExistingReview(t *testing.T) {
	for _, previous := range []bool{true, false} {
		h, ss := laterResult(t, previous)
		req := provider.TurnRequest{SystemPrompt: "as configured", ThinkingLevel: provider.ThinkingMedium, Messages: h}
		model := &stubProvider{reply: `{"action":"skip","outcomes":[` + testOutcome + `]}`}
		var got []MethodPath
		p, _, err := DistillWithOptions(t.Context(), model, req, ss, "", Context, ReviewOptions{Automatic: true, OnEffects: func(_ []Effect, paths []MethodPath) { got = paths }})
		if err != nil || len(model.reqs) != 1 || p.Outcomes != nil || len(got) == 0 {
			t.Fatal(err, got)
		}
		q := model.lastReq
		text := q.Messages[len(h)].Content
		if !strings.Contains(text, "T1 trace") || strings.Contains(text, "previous step=") != previous || q.ThinkingLevel != req.ThinkingLevel || q.SystemPrompt != req.SystemPrompt || !reflect.DeepEqual(q.Messages[:len(h)], h) {
			t.Fatal("prefix, configuration or index changed", text)
		}
		path := got[len(got)-1]
		if path.outcome != "challenges" || path.Hash != skill.Revision([]byte("- A completed batch always leaves the queue empty.")) {
			t.Fatal(path)
		}
		root := t.TempDir()
		f, err := NewFeedback(root, root, skill.NewCatalog(ss))
		if err != nil {
			t.Fatal(err)
		}
		u := skill.Use{Name: path.Name, Version: path.Version, Read: true}
		if err := f.Record([]skill.Use{u}, TurnCost{}); err != nil {
			t.Fatal(err)
		}
		for _, turn := range []string{"first", "first", "repeat result"} {
			if _, err := f.RecordEffects(turn, nil, got...); err != nil {
				t.Fatal(err)
			}
		}
		path.outcome = "supports"
		path.resultHash = skill.Revision([]byte("new observation"))
		for _, turn := range []string{"first", "independent"} {
			if _, err := f.RecordEffects(turn, nil, path); err != nil {
				t.Fatal(err)
			}
		}
		guide := f.Guide("trace", outcomeRule)
		report, _ := f.Report("trace")
		for _, text := range []string{guide, report} {
			if !strings.Contains(text, "support 1 · challenge 1") {
				t.Fatal(text)
			}
		}
		if f.Guide("trace", "- Modified method") != "- Modified method" || f.Methods().Recheck(got) != "" {
			t.Fatal("automatic recheck or leaking annotation")
		}
		all, _ := f.load()
		if c := all[key(u)]; c.Trace.Total() != 0 || c.Helpful+c.Misleading+c.Adopted != 0 {
			t.Fatal("inference became feedback", c)
		}
		raw := readVersion(t, filepath.Join(f.dir, "usage.json"))
		for _, s := range []string{"remaining items", "completed batch", "batch-omega"} {
			if strings.Contains(raw, s) {
				t.Fatal("private content persisted")
			}
		}
	}
}

func TestPriorOutcomeAcrossSessionHooks(t *testing.T) {
	h, ss := laterResult(t, true)
	h = append(h[:6:6], append([]provider.Message{provider.NewUserMessage("prior prompt"), provider.NewUserMessage("generated hint")}, h[6:]...)...)
	plan := `{"missing":[],"outcomes":[` + testOutcome + `]}`
	p := &stubProvider{replies: []string{initialTask, `{"proposals":[]}`, plan}}
	var got []MethodPath
	opts := ReviewOptions{Automatic: true, Synthetic: map[int]bool{6: true, 7: true}, EvidenceStart: 8, OnEffects: func(es []Effect, paths []MethodPath) { got = paths }}
	ps, _, err := DistillBatch(t.Context(), p, provider.TurnRequest{Messages: h}, ss, "", Context, opts)
	if err != nil || len(ps) != 1 || ps[0].Action != "skip" || len(p.reqs) != 3 || len(got) != 1 || got[0].outcome != "challenges" {
		t.Fatal(err, len(p.reqs), got)
	}
	opts.observations = stepObservations(h, opts.EvidenceStart)
	tests, _ := opts.outcomeTests(h, nil, ss, nil)
	for _, claims := range []string{"bad data", "[]", "[" + testOutcome + "," + testOutcome + "]", strings.Replace("["+testOutcome+"]", "challenges", "unknown", 1), strings.Replace("["+testOutcome+"]", "always leaves", "invented", 1)} {
		if got := opts.outcomes(h, tests, []byte(claims)); len(got) > 0 {
			t.Fatal(got)
		}
	}
	path := got[0]
	opts.Methods = MethodHistory{path.Name + "/" + path.Hash: {Stale: 1, Recent: []string{path.resultHash}}}
	if _, index := opts.outcomeTests(h, nil, ss, nil); index != "" || opts.Methods.Recheck(got) != "" {
		t.Fatal("duplicate result requested more work", index)
	}
	path.resultHash = skill.Revision([]byte("another result"))
	if opts.Methods.Recheck([]MethodPath{path}) == "" {
		t.Fatal("new result suppressed")
	}
}

func TestMethodFeedbackMayDisagreeWithLaterOutcome(t *testing.T) {
	h, ss := laterResult(t, false)
	root := t.TempDir()
	f, err := NewFeedback(root, root, skill.NewCatalog(ss))
	if err != nil {
		t.Fatal(err)
	}
	u := skill.Use{Name: "trace", Version: currentRevision(ss[0]), Read: true}
	if err = f.Record([]skill.Use{u}, TurnCost{}); err != nil {
		t.Fatal(err)
	}
	p := &stubProvider{reply: `{"action":"skip","effects":[{"id":1,"rule":"cited","verdict":"helpful","finding":"process completed","answer_quote":"work remains"}],"outcomes":[` + testOutcome + `]}`}
	_, _, err = DistillWithOptions(t.Context(), p, provider.TurnRequest{Messages: h}, ss, "", Context, ReviewOptions{OnEffects: func(es []Effect, paths []MethodPath) {
		if _, err := f.RecordEffects("one", es, paths...); err != nil {
			t.Fatal(err)
		}
	}})
	m := f.Methods()["trace/"+skill.Revision([]byte(outcomeRule))]
	if err != nil || m.Helpful != 1 || m.Challenges != 1 {
		t.Fatal(err, m)
	}
}

func TestOutcomeMatchesTheRightObject(t *testing.T) {
	h, ss := laterResult(t, false)
	first := tracePair("mcp__check", `{"key":"batch-alpha","skill_use":"trace|A completed batch always leaves the queue empty."}`, "process completed", false)
	h = append(h[:3:3], append(first, h[3:]...)...)
	opts := ReviewOptions{observations: stepObservations(h, 0)}
	cs, _ := traceCandidates(h, nil, ss)
	tests, prompt := opts.outcomeTests(h, cs, ss, nil)
	if len(tests) != 1 || !strings.Contains(prompt, "batch-omega") || tests[0].action.Step != 3 {
		t.Fatal(prompt)
	}
	got := opts.outcomes(h, tests, []byte("["+testOutcome+`,{"test":"T2"}]`))
	if len(got) != 1 || got[0].Step != 3 {
		t.Fatal(got)
	}
	hash := func(args string) string { return observationHash("mcp__totals", args, "remaining items: 14") }
	if hash(`{"key":"batch-alpha"}`) == got[0].resultHash || hash(`{ "key":"batch-omega", "skill_use":"other" }`) != got[0].resultHash {
		t.Fatal("observation lost its scope or tracked the annotation")
	}
}
