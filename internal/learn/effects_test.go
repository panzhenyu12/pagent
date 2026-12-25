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

func tracePair(name, args, result string, failed bool) []provider.Message {
	return []provider.Message{
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "call", Name: name, Arguments: json.RawMessage(args)}}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "call", ToolName: name, Content: result, IsError: failed}}),
	}
}

const ruleExcerpt = "Run inspect-jobs using legacy_column"

func traceFixture() []provider.Message {
	m := []provider.Message{provider.NewUserMessage("check the queued job")}
	m = append(m, tracePair("read_skill", `{"name":"trace"}`, "# Revision: 0123456789abcdef\n- "+ruleExcerpt, false)...)
	m = append(m, tracePair("mcp__search", `{"query":"inspect-jobs legacy_column"}`, "worker reports delayed_delivery", false)...)
	return append(m, provider.Message{Role: provider.RoleAssistant, Content: "Observed delayed_delivery in the queue."})
}

func evaluate(t *testing.T, m []provider.Message, claim effectClaim) []Effect {
	t.Helper()
	cs, answer := traceCandidates(m, nil, nil)
	effectPrompt(cs)
	raw, _ := json.Marshal([]effectClaim{claim})
	return validateEffects(cs, answer, raw)
}

func TestTraceEvidenceInOriginalReview(t *testing.T) {
	history := traceFixture()
	want := effectClaim{ID: 1, Rule: ruleExcerpt, Finding: "delayed_delivery", Verdict: "helpful"}
	raw, _ := json.Marshal([]effectClaim{want})
	reply := `{"action":"skip","effects":` + string(raw) + "}"
	base := provider.TurnRequest{SystemPrompt: "original", Tools: []provider.ToolSpec{{Name: "tool"}}, Messages: history, ThinkingLevel: provider.ThinkingMedium}
	for _, tc := range []struct {
		mode    Mode
		enabled bool
	}{{Context, true}, {Independent, true}, {Context, false}} {
		model := &stubProvider{reply: reply}
		var got []Effect
		opts := ReviewOptions{}
		if tc.enabled {
			opts.OnEffects = func(es []Effect, _ []MethodPath) { got = es }
		}
		p, _, err := DistillWithOptions(t.Context(), model, base, nil, "", tc.mode, opts)
		if err != nil || len(model.reqs) != 1 || p.Effects != nil {
			t.Fatal(err, p)
		}
		req := model.lastReq
		index := strings.Contains(req.Messages[len(req.Messages)-1].Content, "Review Skill use")
		if !tc.enabled || tc.mode != Context {
			if index || len(got) != 0 {
				t.Fatal("disabled branch assessed")
			}
			continue
		}
		if !index || !reflect.DeepEqual(req.Messages[:len(history)], history) || req.SystemPrompt != base.SystemPrompt || !reflect.DeepEqual(req.Tools, base.Tools) || req.ThinkingLevel != base.ThinkingLevel {
			t.Fatal("changed prefix or settings")
		}
		if len(got) != 1 || got[0].Verdict != "helpful" || got[0].Step != 2 || got[0].Version != "0123456789abcdef" {
			t.Fatal(got)
		}
	}
}

func TestTraceRejectsWeakOrUnpairedEvidence(t *testing.T) {
	ok := effectClaim{ID: 1, Rule: ruleExcerpt, Finding: "delayed_delivery", Verdict: "helpful"}
	for _, tc := range []struct {
		name   string
		mutate func([]provider.Message, *effectClaim)
		want   string
	}{
		{"made up step", func(m []provider.Message, c *effectClaim) { c.ID = 55 }, "unsupported"},
		{"invented rule", func(m []provider.Message, c *effectClaim) { c.Rule = "fake legacy_column" }, "unsupported"},
		{"unsupported outcome", func(m []provider.Message, c *effectClaim) { c.Finding = "made up" }, "unknown"},
		{"answer only", func(m []provider.Message, c *effectClaim) { m[4].ToolResults[0].Content = "other finding" }, "unknown"},
		{"tool only", func(m []provider.Message, c *effectClaim) { m[5].Content = "no confirmation" }, "unknown"},
		{"copied argument", func(m []provider.Message, c *effectClaim) {
			m[3].ToolCalls[0].Arguments = json.RawMessage(`{"query":"legacy_column delayed_delivery"}`)
		}, "unknown"},
		{"error", func(m []provider.Message, c *effectClaim) { m[4].ToolResults[0].IsError = true }, "unknown"},
		{"citation alone", func(m []provider.Message, c *effectClaim) {
			m[3].ToolCalls[0].Arguments = json.RawMessage(`{"query":"weather","skill_use":"trace|legacy_column"}`)
		}, "unsupported"},
		{"mismatch", func(m []provider.Message, c *effectClaim) { m[4].ToolResults[0].CallID = "wrong" }, ""},
		{"duplicate", func(m []provider.Message, c *effectClaim) {
			m[4].ToolResults = append(m[4].ToolResults, m[4].ToolResults[0])
		}, ""},
		{"secret", func(m []provider.Message, c *effectClaim) {
			m[4].ToolResults[0].Content += " Bearer " + strings.Repeat("x", 25)
		}, ""},
		{"wrong version", func(m []provider.Message, c *effectClaim) { m[2].ToolResults[0].Content = ruleExcerpt }, ""},
		{"later turn", func(m []provider.Message, c *effectClaim) { m[2] = provider.NewUserMessage("next task") }, ""},
		{"before read", func(m []provider.Message, c *effectClaim) { m[1], m[2], m[3], m[4] = m[3], m[4], m[1], m[2] }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := traceFixture(), ok
			tc.mutate(m, &c)
			got := evaluate(t, m, c)
			if tc.want == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Verdict != tc.want {
				t.Fatal(got)
			}
		})
	}
}

func TestTraceNegativeRequiresSpecificRecovery(t *testing.T) {
	for _, tc := range []struct {
		first, answer, verdict, scope, want string
		step                                int
	}{
		{"unknown column legacy_column", "corrected", "stale", "inspect-jobs", "stale", 3},
		{"unknown column legacy_column", "corrected", "stale", "different-operation", "unknown", 3},
		{"timeout: unknown column legacy_column", "corrected", "stale", "inspect-jobs", "unknown", 3},
		{"unknown column legacy_column", "corrected", "stale", "inspect-jobs", "unknown", 2},
		{"unexpected result", "legacy_column was misleading", "misleading", "inspect-jobs", "misleading", 3},
		{"unexpected result", "other field was misleading", "misleading", "inspect-jobs", "unknown", 3},
	} {
		m := traceFixture()[:5]
		m[4].ToolResults[0].Content = tc.first
		m[4].ToolResults[0].IsError = tc.verdict == "stale"
		m = append(m, tracePair("mcp__search", `{"query":"`+tc.scope+` delivery_column"}`, "new evidence confirmed_delay", false)...)
		m = append(m, provider.Message{Role: provider.RoleAssistant, Content: tc.answer + ". Found confirmed_delay"})
		counter := tc.first
		if tc.verdict == "misleading" {
			counter = "legacy_column was misleading"
		}
		got := evaluate(t, m, effectClaim{Counter: counter, ID: 1, Rule: ruleExcerpt, Finding: "confirmed_delay", Verdict: tc.verdict, Recovery: tc.step})
		if len(got) != 1 || got[0].Verdict != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestTraceFeedbackPrivateIdempotentAndSeparate(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	f, _ := NewFeedback(root, root, skill.NewCatalog(ss))
	u := skill.Use{Name: "trace", Version: currentRevision(ss[0]), Read: true}
	if err := f.Record([]skill.Use{u}, TurnCost{}); err != nil {
		t.Fatal(err)
	}
	es := evaluate(t, traceFixture(), effectClaim{ID: 1, Rule: ruleExcerpt, Finding: "delayed_delivery", Verdict: "helpful"})
	es[0].Version = u.Version
	for range 2 {
		if _, err := f.RecordEffects("sensitive turn", es); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := f.load()
	c := all[key(u)]
	if c.Trace.Helpful != 1 || c.Helpful != 0 || c.Adopted != 0 || c.Read != 1 || c.Status() != "unverified" {
		t.Fatal(c)
	}
	for _, s := range []string{"sensitive turn", ruleExcerpt, "delayed_delivery"} {
		if strings.Contains(readVersion(t, filepath.Join(f.dir, "usage.json")), s) {
			t.Fatal("private evidence written")
		}
	}
	es[0].Verdict = "misleading"
	if _, err := f.RecordEffects("second", es); err != nil {
		t.Fatal(err)
	}
	if hit := f.Recall("trace"); len(hit) != 1 || !strings.Contains(hit[0].Advice, "verify") {
		t.Fatal(hit)
	}
	if err := f.Vote(u, "helpful", "trace"); err != nil {
		t.Fatal(err)
	}
	if hit := f.Recall("trace"); len(hit) != 1 || hit[0].Advice != "" {
		t.Fatal(hit)
	}
	for _, report := range []func(string) (string, error){f.Report, f.Timeline} {
		line, err := report("trace")
		if err != nil || !strings.Contains(line, "trace matched 2") || !strings.Contains(line, "explicitly cited actions 0") {
			t.Fatal(line, err)
		}
	}
}

func TestTraceAbstentionAndAmbiguity(t *testing.T) {
	candidates, answer := traceCandidates(traceFixture(), nil, nil)
	effectPrompt(candidates)
	for _, tc := range []struct{ raw, want string }{
		{`[]`, "abstained"},
		{`"malformed"`, "unsupported"},
		{`[{"id":1,"rule":"Run inspect-jobs using legacy_column","finding":"delayed_delivery","verdict":"helpful"},{"id":1,"rule":"Run inspect-jobs using legacy_column","verdict":"misleading"}]`, "unknown"},
	} {
		items := validateEffects(candidates, answer, []byte(tc.raw))
		if len(items) != 1 || items[0].Verdict != tc.want || items[0].FindingHash != "" {
			t.Fatal(tc, items)
		}
	}
}

func TestEffectDoesNotReplaceMergeEvidence(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	ss, _ := skill.Discover(".", root)
	m := traceFixture()
	m[2].ToolResults[0].Content = "# Revision: " + currentRevision(ss[0]) + "\n- " + ruleExcerpt
	model := &stubProvider{reply: `{"action":"merge","skill_name":"trace","changes":[{"kind":"add","scope":"queue","text":"- Verify the consumer lag.","reason":"recovery","quote":"delayed_delivery"}],"effects":[{"id":1,"rule":"Run inspect-jobs using legacy_column","verdict":"helpful","finding":"delayed_delivery"}]}`}
	var effects []Effect
	p, _, err := DistillWithOptions(t.Context(), model, provider.TurnRequest{Messages: m}, ss, "", Context, ReviewOptions{Automatic: true, OnEffects: func(es []Effect, _ []MethodPath) { effects = es }})
	if err != nil || p.Blocked != "" || len(model.reqs) != 1 || len(p.Changes) != 1 || len(effects) != 1 || effects[0].Verdict != "helpful" {
		t.Fatal(err, p, effects)
	}
	file, _ := NewReviewFile(root, root, "trace-check")
	if err = file.Save(&Review{Mode: Context, Digest: "turn", State: "pending", Candidate: p}); err != nil {
		t.Fatal(err)
	}
	data := readVersion(t, file.path)
	if strings.Contains(data, ruleExcerpt) || strings.Contains(data, "delayed_delivery") || strings.Contains(data, "effects") {
		t.Fatal("claim or quote in checkpoint")
	}
	if opts := (ReviewOptions{Automatic: true}); opts.evidence(m, "", ruleExcerpt) != "" {
		t.Fatal("rule text counted as fresh proof")
	}
}

func citedFixture() []provider.Message {
	h := traceFixture()
	h[3].ToolCalls[0].Arguments = json.RawMessage(`{"id":17,"skill_use":"trace|Run inspect-jobs using legacy_column"}`)
	h[4].ToolResults[0].Content = `{"pending":17,"committed":0}`
	h[5].Content = "还有十七条未送达。"
	return h
}

func TestCitedDecisionNeedsSeparateEvidence(t *testing.T) {
	claim := effectClaim{ID: 1, Rule: "cited", Verdict: "helpful", Finding: `"pending":17`, Answer: "十七条未送达"}
	for _, tc := range []struct {
		name   string
		change func([]provider.Message, *effectClaim)
		want   string
	}{
		{"translated answer", func([]provider.Message, *effectClaim) {}, "helpful"},
		{"missing observation", func(h []provider.Message, c *effectClaim) { c.Finding = "" }, "unknown"},
		{"wrong result", func(h []provider.Message, c *effectClaim) { c.Finding = "not observed" }, "unknown"},
		{"wrong answer", func(h []provider.Message, c *effectClaim) { c.Answer = "not in the answer" }, "unknown"},
		{"failed action", func(h []provider.Message, c *effectClaim) { h[4].ToolResults[0].IsError = true }, "unknown"},
		{"user echo", func(h []provider.Message, c *effectClaim) { h[0].Content = c.Finding }, "unknown"},
		{"ambiguous method", func(h []provider.Message, c *effectClaim) {
			h[2].ToolResults[0].Content += "\n- " + ruleExcerpt + " again"
		}, ""},
		{"invented quote", func(h []provider.Message, c *effectClaim) {
			h[3].ToolCalls[0].Arguments = json.RawMessage(`{"id":17,"skill_use":"trace|invented quote"}`)
		}, ""},
		{"no judgement", func(h []provider.Message, c *effectClaim) { c.Verdict = "unknown" }, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, c := citedFixture(), claim
			tc.change(h, &c)
			es := evaluate(t, h, c)
			if tc.want == "" && len(es) == 0 {
				return
			}
			if len(es) != 1 || es[0].Verdict != tc.want || (es[0].FindingHash != "") != (tc.want == "helpful") {
				t.Fatal(es)
			}
		})
	}
	h := citedFixture()
	final := h[5]
	h = append(h[:5], tracePair("mcp__check", `{"queue":"verify pending records"}`, "checked", false)...)
	h = append(h, final)
	claim.Answer, claim.Next, claim.Action = "", 3, "verify pending records"
	if es := evaluate(t, h, claim); len(es) != 1 || es[0].Verdict != "helpful" {
		t.Fatal(es)
	}
	claim.Next = 2
	if es := evaluate(t, h, claim); len(es) != 1 || es[0].Verdict != "unknown" {
		t.Fatal(es)
	}
}

func TestCitationsSurviveLongTaskAndUseExistingReview(t *testing.T) {
	h := citedFixture()
	history := append([]provider.Message(nil), h[:3]...)
	for range 60 {
		history = append(history, tracePair("mcp__check", `{"query":"inspect-jobs legacy_column"}`, "status unknown", false)...)
	}
	history = append(history, h[3:]...)
	cs, answer := turnCandidates(history)
	index := effectPrompt(cs)
	if len(cs) != 61 || !cs[60].indexed || !cs[60].cited || len(cs[60].anchors) != 0 || !strings.Contains(index, "61 trace step=62 mcp__search cited") {
		t.Fatal("lost citation in a long turn")
	}
	if es := validateEffects(cs, answer, nil); len(es) != 1 || es[0].Verdict != "abstained" {
		t.Fatal(es)
	}
	model := &stubProvider{replies: []string{initialTask, `{"proposals":[],"effects":[{"id":61,"rule":"cited","verdict":"helpful","finding":"\"pending\":17","answer_quote":"十七条未送达"}]}`, noGaps}}
	req := provider.TurnRequest{SystemPrompt: "stable", ThinkingLevel: provider.ThinkingMedium, Tools: []provider.ToolSpec{{Name: "mcp__search"}}, Messages: history}
	var got []Effect
	_, _, err := DistillBatch(t.Context(), model, req, nil, "", Context, ReviewOptions{OnEffects: func(es []Effect, _ []MethodPath) { got = es }})
	if err != nil || len(model.reqs) != 3 || len(got) != 1 || got[0].Verdict != "helpful" || got[0].Step != 62 {
		t.Fatal(err, got)
	}
	for i, r := range model.reqs {
		if !reflect.DeepEqual(r.Messages[:len(history)], history) || r.SystemPrompt != req.SystemPrompt || !reflect.DeepEqual(r.Tools, req.Tools) || r.ThinkingLevel != req.ThinkingLevel || strings.Contains(r.Messages[len(history)].Content, "Review Skill use") != (i == 1) {
			t.Fatal("review prefix or call changed", i)
		}
	}
}

func TestUnverifiedClaimsExplainWhyWithoutSavingText(t *testing.T) {
	for _, c := range []effectClaim{{ID: 95}, {ID: 1, Rule: "invented private quote"}, {ID: 1, Rule: "matched", Verdict: "helpful", FactID: 55}} {
		es := evaluate(t, traceFixture(), c)
		if len(es) != 1 || es[0].Verdict != "unsupported" || es[0].Reason == "" || strings.Contains(es[0].String(), "private") {
			t.Fatal(es)
		}
	}
}

func TestPriorReadNeedsUnchangedVisibleRevisionAndCurrentEvidence(t *testing.T) {
	root := t.TempDir()
	v := saveVersion(t, root, "", initial(), 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	h := traceFixture()
	h[2].ToolResults[0].Content = "# Revision: " + v.Revision + "\n- " + ruleExcerpt
	h = append(h, provider.NewUserMessage("next job"))
	h = append(h, tracePair("mcp__search", `{"query":"inspect-jobs legacy_column"}`, "job reports different_delay", false)...)
	h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "Confirmed different_delay."})
	cs, answer := traceCandidates(h, nil, ss)
	if len(cs) != 1 || cs[0].action.Step != 1 || !strings.Contains(effectPrompt(cs), "prior_read") {
		t.Fatal("earlier action included or prior read missing")
	}
	raw := json.RawMessage(`[{"id":1,"rule":"matched","verdict":"helpful","fact_id":1}]`)
	got := validateEffects(cs, answer, raw)
	if len(got) != 1 || !got[0].PriorRead || got[0].Verdict != "helpful" || got[0].FindingHash != skill.Revision([]byte("different_delay")) {
		t.Fatal(got)
	}
	if es := validateEffects(cs, answer, json.RawMessage(`[{"id":1,"rule":"matched","verdict":"helpful","finding":"delayed_delivery"}]`)); len(es) != 1 || es[0].Verdict != "unknown" {
		t.Fatal("earlier finding reused", es)
	}
	if cs, _ := traceCandidates(h[6:], nil, ss); len(cs) > 0 {
		t.Fatal("invisible prior read")
	}
	h[2].ToolResults[0].Content = "# Revision: 1234567890abcdef\n- " + ruleExcerpt
	if cs, _ := traceCandidates(h, nil, ss); len(cs) > 0 {
		t.Fatal("stale version reused")
	}
}
