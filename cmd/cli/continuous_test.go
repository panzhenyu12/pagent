package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

type patchProvider struct {
	*learningProvider
	patches []string
	reviews []provider.TurnRequest
}

func (p *patchProvider) Complete(ctx context.Context, r provider.TurnRequest) (provider.TurnResponse, error) {
	if !strings.Contains(r.Messages[len(r.Messages)-1].Content, "[Learn]") {
		return p.learningProvider.Complete(ctx, r)
	}
	p.reviews = append(p.reviews, r)
	if len(p.patches) == 0 {
		return provider.TurnResponse{}, errors.New("simulated outage")
	}
	text := p.patches[0]
	p.patches = p.patches[1:]
	change := learn.Change{Kind: "add", Scope: "jobs", Reason: "observed", Text: text, Quote: "tool evidence"}
	raw, _ := json.Marshal(learn.Proposal{Action: "merge", SkillName: "job-trace", Changes: []learn.Change{change}})
	return provider.TurnResponse{Text: string(raw)}, nil
}
func continuousFixture(t *testing.T) (*learningController, *patchProvider, agent.TurnResult) {
	t.Helper()
	root := t.TempDir()
	store, _, err := agent.NewDailyStore(filepath.Join(root, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	c, model, turn := learningFixture(t, store)
	c.workspace, c.reviewRoot = root, filepath.Join(root, "personal")
	_, err = learn.Apply(c.reviewRoot, "", &learn.Proposal{Action: "create", SkillName: "job-trace", Description: "Track retries", MarkdownBody: "- Inspect job events."})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := skill.Discover(".", c.reviewRoot)
	if err != nil {
		t.Fatal(err)
	}
	c.catalog.Replace(entries)
	c.focus = "Review job-trace"
	p := &patchProvider{learningProvider: model, patches: []string{"- Inspect queue.", "- Check delivery."}}
	if err = c.sess.SwitchProvider(p); err != nil {
		t.Fatal(err)
	}
	return c, p, turn
}

func TestPendingDraftDoesNotBlockNextReview(t *testing.T) {
	c, p, turn := continuousFixture(t)
	run := c.automatic(t.Context(), &turn)
	if run == nil {
		t.Fatal("no first job")
	}
	c.receive(run())
	if c.ready == nil {
		t.Fatal("no first draft")
	}
	c.offer = false
	c.sess.SetThinkingLevel(provider.ThinkingLow)
	second, err := c.sess.RunTurn(t.Context(), "check delivery")
	if err != nil {
		t.Fatal(err)
	}
	snap := c.sess.LearningSnapshot()
	run = c.automatic(t.Context(), &second)
	if run == nil {
		t.Fatal("pending draft prevented next job")
	}
	q, err := c.storedReview()
	if err != nil || q.State != "pending" || len(q.More) != 1 || q.More[0].State != "running" {
		t.Fatal(q, err)
	}
	r := run()
	line := c.receive(r)
	if r.err != nil || len(p.reviews) != 2 || len(c.ready.Changes) != 2 || !c.offer {
		t.Fatal(line, r.err)
	}
	req := p.reviews[1]
	if req.ThinkingLevel != provider.ThinkingLow || req.SystemPrompt != snap.Request.SystemPrompt || !reflect.DeepEqual(req.Messages[:len(req.Messages)-1], snap.Request.Messages) || !reflect.DeepEqual(req.Tools, snap.Request.Tools) {
		t.Fatal("changed cached prefix")
	}
	if c.automatic(t.Context(), &second) != nil {
		t.Fatal("repeated extraction")
	}
	c.clear()
	c.notice()
	if c.ready == nil || len(c.ready.Changes) != 2 {
		t.Fatal("no restored merge")
	}
	res, err := learn.Apply(c.reviewRoot, "", c.ready)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.tagApplied(c.ready, res); err != nil {
		t.Fatal(err)
	}
	hash, _ := curation.WorkspaceHash(c.workspace)
	labels, err := curation.Load(c.reviewRoot, hash, c.sess.ID())
	if err != nil || len(labels) != 2 || labels[0].TurnStart != 1 || labels[1].TurnStart != 2 || labels[0].SkillVersion != res.Revision || labels[1].SkillVersion != res.Revision {
		t.Fatal(labels, err)
	}
}

func TestOverlappingAutomaticTurnsUseFrozenSnapshots(t *testing.T) {
	c, p, first := continuousFixture(t)
	m := newTUIModel(tuiConfig{rootCtx: t.Context(), sess: c.sess, learner: c, rootDir: c.workspace, learnSkillsDir: c.reviewRoot})
	update := func(msg tea.Msg) tea.Cmd { next, cmd := m.Update(msg); m = next.(tuiModel); return cmd }
	update(tea.WindowSizeMsg{Width: 110, Height: 35})
	job := update(c.finishTurn(first, nil))
	c.sess.SetThinkingLevel(provider.ThinkingHigh)
	t2, err := c.sess.RunTurn(t.Context(), "second task")
	if err != nil {
		t.Fatal(err)
	}
	if update(c.finishTurn(t2, nil)) != nil || len(c.waiting) != 1 {
		t.Fatal("second job not queued")
	}
	q, err := c.storedReview()
	if err != nil || q.State != "running" || len(q.More) != 1 || q.More[0].State != "queued" || q.More[0].Turn.Seq != 2 {
		t.Fatal("missing waiting marker", q, err)
	}
	snap := c.sess.LearningSnapshot()
	c.sess.SetThinkingLevel(provider.ThinkingLow)
	if _, err = c.sess.RunTurn(t.Context(), "later unrelated task"); err != nil {
		t.Fatal(err)
	}
	next := update(runLearningBatch(t, job))
	if next == nil || m.pendingLearn != nil {
		t.Fatal("premature confirmation")
	}
	update(next())
	q, err = c.storedReview()
	if err != nil || len(q.More) != 0 {
		t.Fatal("left a stale marker", err, q)
	}
	if len(p.reviews) != 2 || m.pendingLearn == nil || len(m.pendingLearn.Changes) != 2 || p.reviews[1].ThinkingLevel != provider.ThinkingHigh || !reflect.DeepEqual(p.reviews[1].Messages[:len(p.reviews[1].Messages)-1], snap.Request.Messages) {
		t.Fatal("queued turn drift", len(p.reviews))
	}
}

func TestFailedAndCanceledWorkPreserveEarlierDraft(t *testing.T) {
	c, p, turn := continuousFixture(t)
	c.receive(c.automatic(t.Context(), &turn)())
	p.patches = nil
	turn, err := c.sess.RunTurn(t.Context(), "follow up")
	if err != nil {
		t.Fatal(err)
	}
	late := c.automatic(t.Context(), &turn)
	if _, _, err = c.command(t.Context(), "--dismiss", "", ""); err != nil {
		t.Fatal(err)
	}
	if c.receive(late()) != "" {
		t.Fatal("stale result displayed")
	}
	q, err := c.storedReview()
	if err != nil || q.State != "pending" || len(q.More) != 0 {
		t.Fatal(q, err)
	}
	turn, err = c.sess.RunTurn(t.Context(), "more evidence")
	if err != nil {
		t.Fatal(err)
	}
	r := c.automatic(t.Context(), &turn)()
	c.receive(r)
	if r.err == nil {
		t.Fatal("missed simulated outage")
	}
	q, err = c.storedReview()
	if err != nil || q.State != "pending" || len(q.More) != 1 || q.More[0].State != "failed" {
		t.Fatal(q, err)
	}
	if err = c.advanceReview(); err != nil {
		t.Fatal(err)
	}
	q, err = c.storedReview()
	if err != nil || q.State != "failed" || q.Turn.Seq != 3 {
		t.Fatal(q, err)
	}
}

func TestInterruptedWaitingDraftCanRetry(t *testing.T) {
	c, p, first := continuousFixture(t)
	job := c.automatic(t.Context(), &first)
	second, err := c.sess.RunTurn(t.Context(), "second task")
	if err != nil {
		t.Fatal(err)
	}
	c.automatic(t.Context(), &second)
	result := job()
	c.clear()
	if c.receive(result) != "" {
		t.Fatal("used stale callback")
	}
	q, err := c.storedReview()
	if err != nil || q.State != "pending" || len(q.More) != 1 || q.More[0].State != "queued" {
		t.Fatal(err, q)
	}
	if err := c.advanceReview(); err != nil {
		t.Fatal(err)
	}
	retry, _, err := c.command(t.Context(), "--retry", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if r := retry(); r.err != nil || len(p.reviews) != 2 || r.prop.Changes[0].Text != "- Check delivery." {
		t.Fatal(r.err)
	}
}

func TestRetryCannotOfferDisputedChange(t *testing.T) {
	c, p, turn := continuousFixture(t)
	p.patches = nil
	c.receive(c.automatic(t.Context(), &turn)())
	p.patches = []string{"- Inspect queue.", "- Do not inspect queue.", "- Inspect queue."}
	for _, input := range []string{"inspect", "counterexample"} {
		next, err := c.sess.RunTurn(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		c.receive(c.automatic(t.Context(), &next)())
	}
	q, err := c.storedReview()
	if err != nil || q.State != "failed" || len(q.More) != 1 || q.More[0].State != "conflict" {
		t.Fatal(err, q)
	}
	retry, _, err := c.command(t.Context(), "--retry", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if result := retry(); result.err == nil || result.queue == nil || result.queue.State != "conflict" || len(result.queue.More) > 0 {
		t.Fatal("offered or duplicated a disputed edit", result.err)
	}
}

type traceReviewer struct{ *learningProvider }

func (p traceReviewer) Complete(_ context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	p.requests = append(p.requests, req)
	return provider.TurnResponse{Text: `{"action":"skip","effects":[{"id":1,"rule":"Observe dispatch_id","verdict":"helpful","finding":"missing_receipt"}]}`}, nil
}

func TestReviewRecordsTraceWithoutChangingVotesOrDrafts(t *testing.T) {
	c, model, _ := newLearningFixture(t)
	c.workspace = t.TempDir()
	c.reviewRoot = filepath.Join(c.workspace, "personal")
	f, err := learn.NewFeedback(c.reviewRoot, c.workspace, c.catalog)
	if err != nil {
		t.Fatal(err)
	}
	c.feedback = f
	u := skill.Use{Name: "lookup", Version: "0123456789abcdef", Read: true}
	if err = f.Record([]skill.Use{u}, learn.TurnCost{}); err != nil {
		t.Fatal(err)
	}
	snap := c.sess.LearningSnapshot()
	snap.Provider = traceReviewer{model}
	snap.Request.Messages = []provider.Message{
		provider.NewUserMessage("find missing receipt"),
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "r", Name: "read_skill", Arguments: json.RawMessage(`{"name":"lookup"}`)}}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "r", ToolName: "read_skill", Content: "# Revision: " + u.Version + "\nObserve dispatch_id"}}),
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "s", Name: "rg_search", Arguments: json.RawMessage(`{"pattern":"dispatch_id"}`)}}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "s", ToolName: "rg_search", Content: "missing_receipt"}}),
		{Role: provider.RoleAssistant, Content: "Observed missing_receipt"},
	}
	for i := range 2 {
		run := c.job(t.Context(), snap, learn.Context, "", i == 0, "")
		r := run()
		if r.err != nil || r.prop.Action != "skip" || strings.Contains(learnUsage(r), "inferred helpful") != (i == 0) {
			t.Fatal(r.err, learnUsage(r))
		}
	}
	report, err := f.Report("lookup")
	if err != nil || !strings.Contains(report, "trace matched 1") || !strings.Contains(report, "helpful 0 · misleading 0") {
		t.Fatal(report, err)
	}
}
