package learn

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const decisionJSON = `{"impact":"changed","before":"trust the batch status","observation":"process completed","next":3,"action":"batch-omega","check":"remaining items: 14","risk":"error","guidance":"independent"}`
const trackedEffect = `{"id":1,"rule":"cited","verdict":"unknown","revisit":true,"decision":` + decisionJSON + `}`

func decisionFixture(t *testing.T) ([]provider.Message, []skill.Skill) {
	t.Helper()
	h, ss := laterResult(t, false)
	h[1].Content = "I plan to trust the batch status."
	return h, ss
}

func TestDecisionRequiresObservedAlternativeAndLaterAction(t *testing.T) {
	h, _ := decisionFixture(t)
	eval := func(raw string) Effect {
		t.Helper()
		cs, answer := turnCandidates(h)
		effectPrompt(cs)
		es := validateEffects(cs, answer, json.RawMessage("["+raw+"]"))
		if len(es) != 1 {
			t.Fatal(es)
		}
		return es[0]
	}
	if e := eval(trackedEffect); e.decision == nil || e.decision.Next != 3 || e.revisit != outcomeRule || e.Verdict != "unknown" {
		t.Fatal(e)
	}
	for _, raw := range []string{
		strings.Replace(trackedEffect, "trust the batch status", "Some work remains.", 1),
		strings.Replace(trackedEffect, "process completed", "unseen observation", 1),
		strings.Replace(trackedEffect, `"next":3`, `"next":2`, 1),
		strings.Replace(trackedEffect, "batch-omega", "invented argument", 1),
		strings.Replace(trackedEffect, "remaining items: 14", "missing result", 1),
		trackedEffect + "," + trackedEffect,
	} {
		if e := eval(raw); e.decision != nil || e.revisit != "" {
			t.Fatal("unsupported decision", e)
		}
	}
	h[5].ToolCalls[0].Arguments = json.RawMessage(`{"key":"batch-theta"}`)
	if e := eval(strings.Replace(trackedEffect, "batch-omega", "batch-theta", 1)); e.decision != nil {
		t.Fatal("other object", e)
	}
	h[5].ToolCalls[0].Arguments = json.RawMessage(`{"key":"batch-omega"}`)
	h[6].ToolResults[0].Content = "process completed"
	if e := eval(strings.Replace(trackedEffect, "remaining items: 14", "process completed", 1)); e.decision != nil {
		t.Fatal("repeated observation", e)
	}
	h[6].ToolResults[0].Content = "remaining items: 14"
	h[1].Content = ""
	unknown := strings.NewReplacer("changed", "unknown", `"before":"trust the batch status",`, "", `,"guidance":"independent"`, "").Replace(trackedEffect)
	if e := eval(unknown); e.decision == nil || e.decision.Risk != "error" || e.decision.Impact != "unknown" || e.decision.Guidance != "" {
		t.Fatal("lost error without plan", e)
	}
	if e := eval(strings.Replace(unknown, `,"risk":"error"`, "", 1)); e.decision != nil {
		t.Fatal("empty assessment")
	}
	h[0].Content = "Please inspect the current totals"
	guided := strings.NewReplacer("changed", "same", `"independent"`, `"guided","user":"inspect the current totals"`).Replace(trackedEffect)
	if e := eval(guided); e.decision == nil || e.decision.Guidance != "guided" {
		t.Fatal(e)
	}
	if e := eval(strings.Replace(guided, "inspect the current totals", "inspect different totals", 1)); e.decision != nil {
		t.Fatal("invalid guidance attributed")
	}
	const followup = `{"id":2,"rule":"A completed batch always leaves the queue empty.","action_quote":"batch-omega","verdict":"unknown"}`
	for _, raw := range []string{guided + "," + followup, followup + "," + guided} {
		if e := eval(raw); e.decision == nil || e.decision.Guidance != "guided" || e.Step != 2 || e.Verdict != "unknown" || e.revisit != "" {
			t.Fatal("lost chain or duplicated credit", e)
		}
	}
	h[6].ToolResults[0].CallID = "orphan"
	if e := eval(guided); e.decision != nil {
		t.Fatal("unpaired result attributed")
	}
}

func TestDecisionTrendsAcrossSessions(t *testing.T) {
	h, ss := decisionFixture(t)
	root := t.TempDir()
	f, err := NewFeedback(root, root, skill.NewCatalog(ss))
	if err != nil {
		t.Fatal(err)
	}
	cs, answer := turnCandidates(h)
	effectPrompt(cs)
	es := validateEffects(cs, answer, []byte("["+trackedEffect+"]"))
	u := cs[0].skill
	if err = f.Record([]skill.Use{u}, TurnCost{}); err != nil {
		t.Fatal(err)
	}
	save := func(session, turn string, tokens int, at int64) {
		t.Helper()
		r := Review{Turn: agent.TurnRef{StartedAt: at, Digest: turn, TaskTokens: tokens}, Usage: provider.NormalizedUsage{Output: 20}}
		if _, err := f.RecordReview(session, r, es); err != nil {
			t.Fatal(err)
		}
	}
	save("private one", "digest 1", 300, 1)
	save("private one", "digest 1", 300, 1)
	if _, seen := f.ReviewHistory(Review{Turn: agent.TurnRef{Digest: "digest 1"}}); !seen {
		t.Fatal("assessed review requested again")
	}
	if _, seen := f.ReviewHistory(Review{Turn: agent.TurnRef{Digest: "other"}}); seen {
		t.Fatal("fresh turn skipped")
	}
	save("replay", "copy", 800, 3)
	es[0].decision.Evidence = "second"
	save("private one", "digest 2", 500, 2)
	report, _ := f.Report(u.Name)
	if !strings.Contains(report, "no cross-session comparison") {
		t.Fatal(report)
	}
	es[0].decision.Risk = "avoided"
	es[0].decision.Guidance = "guided"
	es[0].decision.Evidence = "third"
	save("private two", "digest 3", 100, 5)
	es[0].decision.Risk = ""
	es[0].decision.Guidance = ""
	es[0].decision.Impact = "same"
	es[0].decision.Evidence = "fourth"
	save("private three", "digest 4", 200, 4)
	es[0].decision.Evidence = "unknown timing"
	save("legacy", "digest 5", 900, 0)
	f, _ = NewFeedback(root, root, skill.NewCatalog(ss))
	report, _ = f.Report(u.Name)
	if !strings.Contains(report, "first session (inferred) changed · risk error") || !strings.Contains(report, "later sessions changed 1/2 · errors 0/1 · guided 1/1 · avg task tokens 150 (n=2) · avg review tokens 20 (n=2)") {
		t.Fatal(report)
	}
	line, _ := f.Timeline(u.Name)
	if strings.Count(line, "step 2→3") != 5 || !strings.Contains(line, "repeat evidence, excluded") {
		t.Fatal(line)
	}
	raw := readVersion(t, filepath.Join(f.dir, "usage.json"))
	for _, s := range []string{"private one", "digest 1", "batch-omega", "process completed", "trust the batch status", "remaining items", outcomeRule} {
		if strings.Contains(raw, s) {
			t.Fatal("stored a raw excerpt", s)
		}
	}
}

func TestDecisionReopensVerifiedCorrectionOnce(t *testing.T) {
	h, ss := decisionFixture(t)
	root := filepath.Dir(filepath.Dir(ss[0].AbsPath))
	f, _ := NewFeedback(root, root, skill.NewCatalog(ss))
	change := Change{Kind: "correct", Target: outcomeRule, Text: "- Check outstanding work independently after a batch.", Scope: "batch", Reason: "pending after completion", Quote: "remaining items: 14"}
	revision, _ := json.Marshal(map[string]any{"proposals": []Proposal{{Action: "merge", SkillName: "trace", Changes: []Change{change}}}})
	m := &stubProvider{replies: []string{initialTask, `{"proposals":[],"effects":[` + trackedEffect + `]}`, noGaps, string(revision), keepOne}}
	var effects []Effect
	opts := ReviewOptions{Automatic: true, ReviewChanges: true, OnEffects: func(got []Effect, _ []MethodPath) { effects = got }}
	ps, _, err := DistillBatch(t.Context(), m, provider.TurnRequest{Messages: h}, ss, "trace", Context, opts)
	if err != nil || len(ps) != 1 || len(ps[0].Changes) != 1 || len(m.reqs) != 5 || ps[0].Changes[0] != change {
		t.Fatal(ps, len(m.reqs), err)
	}
	if !strings.Contains(m.reqs[3].Messages[len(h)].Content, "Reconsider trace method") || len(revisionRequests(effects, ps, ss)) != 0 {
		t.Fatal("incorrect correction request")
	}
	if report, _ := f.Report(""); strings.Contains(report, "correction") {
		t.Fatal("draft became a correction")
	}
	result := saveVersion(t, root, "", ps[0], 2)
	if len(revisionRequests(effects, nil, ss)) != 0 {
		t.Fatal("stale target")
	}
	if err = f.RecordCorrection("original", ps[0], result, true); err != nil {
		t.Fatal(err)
	}
	u := skill.Use{Name: "trace", Version: result.Revision, Read: true}
	if err = f.Record([]skill.Use{u}, TurnCost{}); err != nil {
		t.Fatal(err)
	}
	e := Effect{Name: u.Name, Version: u.Version, RuleHash: skill.Revision([]byte(change.Text)), Verdict: "unknown", decision: &decision{Impact: "changed", Risk: "avoided"}}
	for _, session := range []string{"original", "historical", "replay", "later"} {
		r := Review{Turn: agent.TurnRef{Digest: session, StartedAt: time.Now().Add(time.Minute).UnixNano()}}
		e.decision.Evidence = session
		if session == "historical" {
			r.Turn.StartedAt = 1
		}
		if session == "replay" {
			e.decision.Evidence = "historical"
		}
		if _, err = f.RecordReview(session, r, []Effect{e}); err != nil {
			t.Fatal(err)
		}
		report, _ := f.Report("trace")
		if !strings.Contains(report, "auto-merged correction") || strings.Contains(report, "awaiting later session") != (session != "later") {
			t.Fatal(report)
		}
	}
}

func TestMatchedMethodDoesNotRequireHelpfulVerdict(t *testing.T) {
	got := evaluate(t, traceFixture(), effectClaim{ID: 1, Rule: "matched", Verdict: "unknown"})
	if len(got) != 1 || got[0].Verdict != "unknown" || got[0].RuleHash == "" {
		t.Fatal(got)
	}
}

func TestUnknownComparisonDoesNotImplySameOrIndependent(t *testing.T) {
	got := trend([]decision{{Session: "before", Impact: "same", Guidance: "guided"}, {Session: "after", Impact: "unknown", Risk: "error"}})
	if !strings.Contains(got, "later sessions changed unknown · errors 1/1 · guided unknown") {
		t.Fatal(got)
	}
}
