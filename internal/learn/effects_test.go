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
	cs, answer := traceCandidates(m, nil)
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
	candidates, answer := traceCandidates(traceFixture(), nil)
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
