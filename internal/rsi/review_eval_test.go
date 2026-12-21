package rsi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/reconcile"
)

func TestReconcileTemplate(t *testing.T) {
	p := goodProposal()
	if _, _, err := renderEdit(p, "", reconcileHook); err == nil {
		t.Fatal("allowed prompt edit")
	}
	p.Component = "control_flow"
	p.Rule = `Recheck the "sum".`
	path, src, err := renderEdit(p, "", reconcileHook)
	if err != nil || path != hookDir+"/pipeline.go" || len(lintGo(path, src)) > 0 {
		t.Fatal(err, lintGo(path, src))
	}
	compileHookTest(t, src, `package hooks
 import("context";"testing";"strings")
 func TestReview(t *testing.T){
 ctx:=context.Background()
 p:=NewPipeline()
 v:=CompleteView{UserInput:"group:count:sum, total:count:sum",Answer:"a:1:5,total:1:6"}
 if !strings.HasSuffix(p.BeforeComplete(ctx,v).BouncePrompt, "Recheck the \"sum\"."){t.Fatal("missing review")}
 v.Bounces=1
 if p.BeforeComplete(ctx,v).BouncePrompt!=""{t.Fatal("second review")}
 v.Bounces=0
 v.Answer="a:1:5,total:1:5"
 if p.BeforeComplete(ctx,v).BouncePrompt!="" || p.BeforeModelCall(ctx, ModelCallView{TurnStart:true,UserInput:v.UserInput}).AppendUserNotes!=""{t.Fatal("unnecessary intervention")}
 }`)
}

func TestReconcileTrace(t *testing.T) {
	ctx := context.Background()
	const rule = "Verify the discrepancy."
	const bad = "x:1:7,total:2:7"
	const good = "x:2:7,total:2:7"
	task := TaskSpec{ID: "aggregate", Prompt: "group:count:sum,total:count:sum", Grader: GraderSpec{Kind: "regex", AnswerRegex: []string{"^" + good + "$"}}}
	msg := func(role provider.Role, text string) agent.SessionEvent {
		return agent.SessionEvent{Type: agent.EventMessage, Message: &provider.Message{Role: role, Content: text}}
	}
	user := msg(provider.RoleUser, task.Prompt)
	user.Origin = agent.OriginUser
	note := msg(provider.RoleUser, reconcile.Check(task.Prompt, bad).Reason+" "+rule)
	note.Origin, note.OriginSubtype = agent.OriginHook, agent.SubtypeBeforeComplete
	step := func(n int) agent.SessionEvent {
		return agent.SessionEvent{Type: agent.EventStep, Step: &agent.StepTrace{Step: n, Phase: "loop", StopReason: "end_turn", Usage: provider.NormalizedUsage{UncachedInput: 10}}}
	}
	answer := func(s string) agent.SessionEvent { return msg(provider.RoleAssistant, s) }
	row := sample(task.ID, 0, 1, 20)
	row.Steps, row.Answer, row.TaskFingerprint = 2, good, task.fingerprint()
	events := []agent.SessionEvent{user, step(1), answer(bad), note, step(2), answer(good)}
	d, check, err := inspectDraft(ctx, task, row, rule, events)
	if err != nil || !check.CrossChecked || d == nil || d.Grade.Passed || d.Usage.TotalTokens() != 10 {
		t.Fatal(d, check, err)
	}
	wrong := note
	wrong.OriginSubtype = agent.SubtypeBeforeModel
	forged := note
	forged.Message = &provider.Message{Role: provider.RoleUser, Content: "different"}
	for _, invalid := range [][]agent.SessionEvent{
		{user, step(1), note, answer(bad), step(2), answer(good)},
		{user, step(1), answer(good), note, step(2), answer(good)},
		{user, step(1), answer(bad), wrong, step(2), answer(good)},
		{user, step(1), answer(bad), forged, step(2), answer(good)},
		{user, step(1), answer(bad), note, note, step(2), answer(good)},
		{user, step(1), answer(bad), note, step(2), answer(good), {HookFailure: "timeout"}},
	} {
		if _, _, err := inspectDraft(ctx, task, row, rule, invalid); err == nil {
			t.Fatal("accepted unverified intervention")
		}
	}
	missing := sample(task.ID, 0, 0, 10)
	missing.Steps, missing.Answer = 1, bad
	if _, _, err := inspectDraft(ctx, task, missing, rule, events[:3]); err == nil {
		t.Fatal("missed missing review")
	}

	trace := func(name string, seq []agent.SessionEvent) string {
		path := filepath.Join(t.TempDir(), name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, e := range seq {
			if err := json.NewEncoder(f).Encode(e); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	row.TracePath = trace("triggered", events)
	other := row
	other.TrialIdx, other.Steps, other.Usage.UncachedInput, other.WeightedUnits = 1, 1, 10, 10
	other.TracePath = trace("clean", []agent.SessionEvent{user, step(1), answer(good)})
	a, b := []TrialResult{row, other}, []TrialResult{row, other}
	report, err := reviewPairs(ctx, []TaskSpec{task}, a, b, rule)
	if err != nil || report.Eligible.Pairs != 2 || report.Parsed != 2 || report.CrossChecked != 2 ||
		report.Triggered.Pairs != 1 || report.Triggered.Fixed != 0 || report.Untriggered.Pairs != 1 ||
		report.DraftToFinal.Fixed != 1 || report.DraftToFinal.TokensBefore != 10 || report.DraftToFinal.TokensAfter != 20 {
		t.Fatal(report, err)
	}
}

func TestReconcileVeto(t *testing.T) {
	for _, tc := range []struct {
		p      ReviewPair
		reason string
	}{
		{ReviewPair{}, "no_hook_activation"},
		{ReviewPair{Pairs: 1}, "no_review_gain"},
		{ReviewPair{Pairs: 2, Fixed: 1, Hurt: 1}, "no_review_gain"},
		{ReviewPair{Pairs: 1, Fixed: 1}, "score_gain"},
	} {
		d := Decision{Accepted: true, Novel: true, Reasons: []string{"score_gain"}}
		d.applyReview(&ReviewReport{DraftToFinal: tc.p})
		if d.Accepted != (tc.reason == "score_gain") || d.Novel != (tc.p.Pairs > 0) || !slices.Equal(d.Reasons, []string{tc.reason}) {
			t.Fatal(d)
		}
	}
	d := Decision{Reasons: []string{"soft_hurt"}}
	d.applyReview(&ReviewReport{DraftToFinal: ReviewPair{Pairs: 1, Fixed: 1}})
	if d.Accepted || strings.Join(d.Reasons, ",") != "soft_hurt" {
		t.Fatal("veto promoted candidate")
	}
}
