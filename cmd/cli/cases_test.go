package main

import (
	"context"
	"encoding/json"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/harness/substrate"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"strings"
	"testing"
)

type caseProvider struct{ stubProvider }

func (p *caseProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if strings.HasPrefix(req.Messages[len(req.Messages)-1].Content, "Independently compare") {
		return provider.TurnResponse{Text: `{"verdict":"pass","issues":[]}`}, nil
	}
	if strings.Contains(req.Messages[len(req.Messages)-1].Content, "ENTIRE numbered Skill") {
		return provider.TurnResponse{Text: `{"action":"merge","markdown_body":"- Check clock.\n- Check queue.","layout":[{"method":"compare queue times","blocks":[2,1]}]}`}, nil
	}
	return provider.TurnResponse{Text: `{"action":"create","skill_name":"demo","description":"debug queue","markdown_body":"- Check queue.\n\n- Check clock.","example":{"title":"Retry","clue":"Job replay","turn":"lost offset","check":"verify saved key","except":"clock skew","quote":"tool evidence"}}`}, nil
}
func TestLearnAndRetrieveCase(t *testing.T) {
	c, _, turn := newLearningFixture(t)
	root := t.TempDir()
	c.reviewRoot, c.workspace = root, root
	v := 2
	c.cfg.MaxCases = &v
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
	primary := withCaseHints(versionedSkillTool(substrate.ReadSkill(c.catalog, []string{root})), c.catalog, root)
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
