package learn

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestMethodPathsAreNotVotes(t *testing.T) {
	for _, tc := range []struct{ operation, key, finding string }{
		{"compare-editions", "catalog_number", "missing_volume"},
		{"reconcile-inventory", "warehouse_code", "unexpected_stock"},
	} {
		args := "{\"query\":\"" + tc.operation + " " + tc.key + "\"}"
		line := "- Use " + tc.operation + " with " + tc.key + "."
		h := []provider.Message{provider.NewUserMessage("check coverage")}
		h = append(h, tracePair("read_skill", `{"name":"trace"}`, "# Revision: 0123456789abcdef\n"+line, false)...)
		h = append(h, tracePair("mcp__find", args, "unrelated", false)...)
		h = append(h, tracePair("mcp__find", args, tc.finding, false)...)
		h = append(h, provider.NewUserMessage("synthetic review"), provider.Message{Role: provider.RoleAssistant, Content: tc.finding})
		paths := TracePaths(h)
		if len(paths) != 1 || !paths[0].InAnswer || paths[0].Step != 3 || paths[0].Hash != skill.Revision([]byte(line)) {
			t.Fatal(paths)
		}
		h[0].Content = tc.finding
		if got := TracePaths(h); len(got) != 1 || got[0].InAnswer {
			t.Fatal("user supplied finding counted", got)
		}
		h[2].ToolResults[0].Content += "\n" + line + " variant"
		if got := TracePaths(h); len(got) != 0 {
			t.Fatal("ambiguous line", got)
		}
		h[2].ToolResults[0].Content = "# Revision: 0123456789abcdef\n# Evidence: " + line
		if got := TracePaths(h); len(got) > 0 {
			t.Fatal("policy treated as evidence")
		}
	}
}

func TestFailedMethodCanPromptRecheckWithoutCredit(t *testing.T) {
	h := traceFixture()
	result := &h[4].ToolResults[0]
	result.Content, result.IsError = "unknown field legacy_column: delayed_delivery", true
	paths := TracePaths(h)
	history := MethodHistory{"trace/" + skill.Revision([]byte("- "+ruleExcerpt)): {Stale: 1}}
	if len(paths) != 1 || paths[0].InAnswer || history.Recheck(paths) != "trace" {
		t.Fatal(paths)
	}
	result.Content = "timeout"
	if history.Recheck(TracePaths(h)) != "" {
		t.Fatal("transient error requested a recheck")
	}
}

func TestMethodEvidenceStaysWithUnchangedLine(t *testing.T) {
	root := t.TempDir()
	first := saveVersion(t, root, "", initial(), 1)
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFeedback(root, root, skill.NewCatalog(skills))
	if err != nil {
		t.Fatal(err)
	}
	const stable = "- Check UTC timestamps."
	good, bad := skill.Revision([]byte(stable)), skill.Revision([]byte(correction.Target))
	u := skill.Use{Name: "trace", Version: first.Revision, Read: true}
	path := MethodPath{Name: u.Name, Version: u.Version, Hash: bad, InAnswer: true}
	if err = f.Observe([]skill.Use{u}, TurnCost{}, []MethodPath{path}, skill.Use{}); err != nil {
		t.Fatal(err)
	}
	if len(f.Methods()) != 0 {
		t.Fatal("literal overlap became a rating")
	}
	mark := func(turn string) {
		t.Helper()
		ratings := []Effect{{Name: u.Name, Version: u.Version, RuleHash: bad, Step: 2, Recovery: 3, Verdict: "stale"}, {Name: u.Name, Version: u.Version, RuleHash: good, Step: 4, Verdict: "helpful"}}
		if _, err := f.RecordEffects(turn, ratings); err != nil {
			t.Fatal(err)
		}
	}
	mark("prior turn")
	mark("prior turn")
	if m := f.Methods(); m["trace/"+bad].Stale != 1 || m["trace/"+good].Helpful != 1 || m.Recheck([]MethodPath{path}) != "trace" {
		t.Fatal(m)
	}
	if err = f.Observe(nil, TurnCost{}, nil, u); err != nil {
		t.Fatal(err)
	}
	all, _ := f.load()
	if c := all[key(u)]; c.Trace.Total() != 1 || c.Trace.Unknown != 1 || c.Paths != (PathCounts{1, 1, 1}) {
		t.Fatal(c)
	}
	next := patchProposal(t, root, Context, true, Change{Kind: "add", Scope: "local", Text: "- Keep a margin.", Reason: "late", Quote: "a retry may arrive late"})
	second := saveVersion(t, root, "", next, 2)
	u.Version = second.Revision
	if err = f.Record([]skill.Use{u}, TurnCost{}); err != nil {
		t.Fatal(err)
	}
	mark("another turn")
	m := f.Methods()
	if m["trace/"+good].Helpful != 2 || m["trace/"+bad].Stale != 2 || m.summary("other", stable) != "" || m.summary("trace", correction.Text) != "" {
		t.Fatal(m)
	}
	report, _ := f.Report("trace")
	if !strings.Contains(report, "stale 2") || !strings.Contains(report, "helpful 2") || !strings.Contains(report, "later user clues 1") {
		t.Fatal(report)
	}
	if raw := readVersion(t, filepath.Join(f.dir, "usage.json")); strings.Contains(raw, "prior turn") || strings.Contains(raw, stable) || strings.Contains(raw, correction.Target) {
		t.Fatal("persisted raw evidence")
	}
	guide := f.Guide(u.Name, before)
	if !strings.Contains(guide, "stale 2") || !strings.Contains(guide, "helpful 2") || !strings.Contains(guide, stable) {
		t.Fatal(guide)
	}
	orig := readVersion(t, first.SkillPath)
	reply, _ := json.Marshal(Proposal{Action: "merge", SkillName: u.Name, Changes: []Change{correction}})
	model := &stubProvider{reply: string(reply)}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("check trace"), provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "e", Name: "find"}}}, provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "e", ToolName: "find", Content: proof}})}}
	candidate, _, err := DistillWithOptions(t.Context(), model, req, skills, "trace", Context, ReviewOptions{Automatic: true, Methods: m})
	if err != nil || len(model.reqs) != 1 || !strings.Contains(model.lastReq.Messages[3].Content, "stale 2") || candidate.Blocked != "" || strings.Contains(candidate.MarkdownBody, "# Evidence:") || readVersion(t, first.SkillPath) != orig {
		t.Fatal("revision failed", err)
	}
	saveVersion(t, root, "", candidate, 3)
	revised := f.Guide(u.Name, readVersion(t, first.SkillPath))
	if strings.Contains(revised, "stale 2") || !strings.Contains(revised, correction.Text) || !strings.Contains(revised, "helpful 2") {
		t.Fatal(revised)
	}
	if _, err = f.RecordEffects("contrary", []Effect{{Name: u.Name, Version: u.Version, RuleHash: bad, Step: 3, Verdict: "helpful"}}); err != nil || !strings.Contains(f.Methods().summary(u.Name, correction.Target), "helpful 1 · stale 2") {
		t.Fatal("counterexample ignored", err)
	}
	path.Version = u.Version
	if _, err := f.RecordEffects("completed review", []Effect{{Name: u.Name, Version: u.Version, Verdict: "abstained"}}, path); err != nil || f.Methods().Recheck([]MethodPath{path}) != "" {
		t.Fatal("same counterexample triggered twice", err)
	}
	mark("new negative evidence")
	if f.Methods().Recheck([]MethodPath{path}) != "trace" {
		t.Fatal("new evidence ignored")
	}
}

func TestSeparateMethodClaimsAndFollowupClues(t *testing.T) {
	h := traceFixture()[:5]
	h[2].ToolResults[0].Content += "\n- Run compare-counts with warehouse_code"
	h = append(h, tracePair("mcp__search", `{"query":"compare-counts warehouse_code"}`, "surplus_detected", false)...)
	h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "delayed_delivery surplus_detected"})
	cs, answer := traceCandidates(h, nil, nil)
	effectPrompt(cs)
	raw := json.RawMessage(`[{"id":1,"rule":"inspect-jobs using legacy_column","finding":"delayed_delivery","verdict":"helpful"},{"id":2,"rule":"compare-counts with warehouse_code","finding":"surplus_detected","verdict":"helpful"}]`)
	es := validateEffects(cs, answer, raw)
	if len(es) != 2 || es[0].Verdict != "helpful" || es[1].Verdict != "helpful" || es[0].RuleHash == es[1].RuleHash || es[0].RuleHash != skill.Revision([]byte("- "+ruleExcerpt)) {
		t.Fatal(es)
	}
	if NewClue("previous", h) {
		t.Fatal("invented clue")
	}
	h[0].Content = "also check warehouse_code"
	if !NewClue("previous", h) || NewClue("already checked warehouse_code", h) {
		t.Fatal("clue attribution")
	}
}

func TestIndexedFindingIsBoundToAction(t *testing.T) {
	cs, answer := traceCandidates(traceFixture(), nil, nil)
	if !strings.Contains(effectPrompt(cs), `fact_id=1:"delayed_delivery"`) {
		t.Fatal("verified fact missing from index")
	}
	raw := json.RawMessage(`[{"id":"invalid"},{"id":1,"rule":"matched","fact_id":1,"verdict":"helpful"}]`)
	got := validateEffects(cs, answer, raw)
	if len(got) != 1 || got[0].Verdict != "helpful" || got[0].FindingHash != skill.Revision([]byte("delayed_delivery")) {
		t.Fatal(got)
	}
	for _, claim := range []effectClaim{
		{ID: 1, Rule: "matched", FactID: 2, Verdict: "helpful"},
		{ID: 1, Rule: "matched", FactID: 1, Finding: "invented", Verdict: "helpful"},
	} {
		if got := evaluate(t, traceFixture(), claim); len(got) != 1 || got[0].Verdict != "unsupported" {
			t.Fatal(got)
		}
	}
}

func TestVerifiedReferenceNeedsActionAndFact(t *testing.T) {
	h := traceFixture()
	claim := effectClaim{ID: 1, Rule: "matched", Verdict: "helpful", Finding: "delayed_delivery"}
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "helpful" || got[0].RuleHash != skill.Revision([]byte("- "+ruleExcerpt)) {
		t.Fatal(got)
	}
	claim.Finding = "made_up_result"
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict == "helpful" {
		t.Fatal(got)
	}
	claim.Finding = "delayed_delivery"
	h[2].ToolResults[0].Content += "\n- " + ruleExcerpt + " another"
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "unsupported" {
		t.Fatal("ambiguous", got)
	}
	h = traceFixture()
	h[3].ToolCalls[0].Arguments = json.RawMessage(`{"query":"legacy_column"}`)
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "unsupported" {
		t.Fatal("single coincidental anchor", got)
	}
}

func TestMethodSuspensionDoesNotAuthorizeRetirement(t *testing.T) {
	root := t.TempDir()
	a := initial()
	const bad = "- Use attempt ID for all retries."
	a.MarkdownBody = "# Queue\n\n" + bad + "\n\n- Check UTC timestamps."
	saveVersion(t, root, "", a, 1)
	ss, _ := skill.Discover(".", root)
	m := MethodHistory{"trace/" + skill.Revision([]byte(bad)): {Stale: 2}}
	opts := ReviewOptions{Organize: true, Target: "trace", Methods: m}
	plan := `{"action":"merge","markdown_body":"- Check UTC timestamps.","layout":[{"blocks":[1],"retire":true,"reason":"attempt changes","quote":"a single job emitted two attempt IDs"},{"blocks":[2],"method":"check timestamps"}]}`
	if _, _, err := DistillWithOptions(t.Context(), &stubProvider{replies: []string{plan, plan}}, provider.TurnRequest{}, ss, "", Context, opts); err == nil {
		t.Fatal("retired from counters alone")
	}
	model := &stubProvider{replies: []string{plan, auditPass}}
	p, _, err := DistillWithOptions(t.Context(), model, sampleReq(), ss, "", Context, opts)
	if err != nil {
		t.Fatal(err)
	}
	req := model.reqs[0]
	if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "stale 2") || strings.Contains(p.Body(), bad) || !strings.Contains(p.Body(), "Check UTC timestamps.") {
		t.Fatal("incorrect retirement", p.Body())
	}
	saveVersion(t, root, "", p, 2)
	restored, err := PlanRestore(root, "", "trace", 1)
	if err != nil || !strings.Contains(restored.Body(), bad) {
		t.Fatal("source not recoverable", err)
	}
}
