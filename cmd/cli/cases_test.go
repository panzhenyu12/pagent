package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/harness/substrate"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

type caseProvider struct{ stubProvider }

func (p *caseProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if strings.Contains(req.Messages[len(req.Messages)-1].Content, "[Learn evidence review]") {
		return provider.TurnResponse{Text: `{"repairs":[{"id":1,"decision":"keep"},{"id":2,"decision":"keep"},{"id":3,"decision":"revise","example":{"title":"Retry","clue":"Job replay","turn":"lost offset","check":"verify saved key","except":"clock skew","quote":"tool evidence"}}]}`}, nil
	}
	if strings.HasPrefix(req.Messages[len(req.Messages)-1].Content, "Independently compare") {
		return provider.TurnResponse{Text: `{"verdict":"pass","issues":[]}`}, nil
	}
	if strings.Contains(req.Messages[len(req.Messages)-1].Content, "ENTIRE numbered Skill") {
		return provider.TurnResponse{Text: `{"action":"merge","markdown_body":"- Check clock.\n- Check queue.","layout":[{"method":"compare queue times","blocks":[2,1]}]}`}, nil
	}
	return provider.TurnResponse{Text: `{"action":"create","skill_name":"demo","description":"debug queue","changes":[{"kind":"add","text":"- Check queue.","quote":"tool evidence","scope":"queue","reason":"observed"},{"kind":"add","text":"- Check clock.","quote":"tool evidence","scope":"time","reason":"observed"}],"example":{"title":"draft","clue":"Job replay","turn":"lost offset","check":"verify saved key","except":"clock skew","quote":"tool evidence"}}`}, nil
}
func TestLearnAndRetrieveCase(t *testing.T) {
	c, _, turn := newLearningFixture(t)
	root := t.TempDir()
	c.reviewRoot, c.workspace = root, root
	v := 2
	c.cfg.MaxCases = &v
	on := true
	c.cfg.ReviewChanges = &on
	if err := c.sess.SwitchProvider(&caseProvider{stubProvider{"mock", "runtime"}}); err != nil {
		t.Fatal(err)
	}
	c.receive(c.automatic(t.Context(), &turn)())
	if c.ready == nil {
		t.Fatal("not extracted")
	}
	out, err := learn.Apply(root, "", c.ready)
	if err != nil {
		t.Fatal(err)
	}
	c.clear()
	if err := c.forgetReview(); err != nil {
		t.Fatal(err)
	}
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	c.catalog.Replace(ss)
	primary := withCaseHints(versionedSkillTool(substrate.ReadSkill(c.catalog, []string{root}), nil), c.catalog, root)
	body, e := primary.Handler(t.Context(), json.RawMessage(`{"name":"demo"}`))
	if e != nil || !strings.Contains(body, out.Revision) || !strings.Contains(body, "Retry") || strings.Contains(body, "lost offset") {
		t.Fatal(e, body)
	}
	secondary := readCaseTool(c.catalog, root)
	got, e := secondary.Handler(t.Context(), json.RawMessage(`{"name":"demo","query":"job replay"}`))
	if e != nil || !strings.Contains(got, "lost offset") {
		t.Fatal(e, got)
	}
	job, _, err := c.command(t.Context(), "--organize demo", root, "")
	if err != nil {
		t.Fatal(err)
	}
	r := job()
	if r.err != nil || !strings.HasPrefix(r.prop.Body(), "- Check clock.") {
		t.Fatal(r.err, r.prop)
	}
}
func TestBudgetStopSwitch(t *testing.T) {
	h, err := harness.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	g := h.Config.Guard
	if budgetStopEnabled(g, nil, false) || !budgetStopEnabled(g, map[string]bool{"budget": true}, false) || !budgetStopEnabled(g, map[string]bool{"budget-stop": true}, true) {
		t.Fatal("flag defaults")
	}
	yes := true
	g.BudgetStop = &yes
	if !budgetStopEnabled(g, nil, false) || budgetStopEnabled(g, map[string]bool{"budget": true, "budget-stop": true}, false) {
		t.Fatal("flag precedence")
	}
	guard := agent.NewLoopGuard(agent.LoopGuardConfig{MaxWeightedBudget: 1, MaxSteps: 2, DisableBudgetStop: true})
	guard.RecordStep(provider.NormalizedUsage{Output: 100})
	if stop, _ := guard.ShouldStop(); stop || guard.Stats().WeightedUsed <= 1 || !strings.Contains(formatBudget(guard.Stats()), "off") {
		t.Fatal(guard.Stats())
	}
	guard.RecordStep(provider.NormalizedUsage{Output: 100})
	if stop, reason := guard.ShouldStop(); !stop || !strings.Contains(reason, "max steps") {
		t.Fatal("step stop missing")
	}
}

func TestReadSkillTopicsShareRevision(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	md := skill.JoinReferences("---\nname: demo\ndescription: Read queue\n---\n\nCheck first.", []skill.Reference{
		{Title: "Time", Text: "Use UTC."}, {Title: "Queue", Text: "Read queue state."},
	}) + "\n\n- New constraint."
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0600); err != nil {
		t.Fatal(err)
	}
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	catalog := skill.NewCatalog(ss)
	def := withCaseHints(versionedSkillTool(substrate.ReadSkill(catalog, []string{root}), nil), catalog, root)
	for _, tt := range []struct{ input, want, avoid string }{
		{`{"name":"demo"}`, "New constraint", "Use UTC."},
		{`{"name":"demo","topic":1}`, "Use UTC.", "Read queue state."},
		{`{"name":"demo","topic":2}`, "Read queue state.", "Use UTC."},
	} {
		text, err := def.Handler(t.Context(), json.RawMessage(tt.input))
		if err != nil || !strings.HasPrefix(text, "# Revision: "+skill.Revision([]byte(md))+"\n") || !strings.Contains(text, tt.want) || strings.Contains(text, tt.avoid) {
			t.Fatal(err, text)
		}
		if tt.want == "New constraint" && !strings.Contains(text, "2. Queue") {
			t.Fatal(text)
		}
	}
	for _, bad := range []string{`{"name":"demo","topic":0}`, `{"name":"demo","topic":3}`, `{"name":"../demo","topic":1}`} {
		if _, err := def.Handler(t.Context(), json.RawMessage(bad)); err == nil {
			t.Fatal("invalid topic or unregistered name accepted")
		}
	}
}
