package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type learningProvider struct {
	stubProvider
	requests []provider.TurnRequest
}

func (p *learningProvider) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	p.requests = append(p.requests, req)
	if strings.Contains(req.Messages[len(req.Messages)-1].Content, "[Learn]") || strings.Contains(req.SystemPrompt, "[Learn]") {
		return provider.TurnResponse{Text: `{"action":"create","skill_name":"job-trace","description":"Track a retry","changes":[{"kind":"add","text":"Use the stable ID.","scope":"jobs","reason":"verified","quote":"tool evidence"}]}`, Usage: provider.NormalizedUsage{CacheRead: 800, UncachedInput: 200, Output: 60}}, nil
	}
	if req.Messages[len(req.Messages)-1].Role == provider.RoleUser {
		return provider.TurnResponse{StopReason: provider.StopToolUse, ToolCalls: []provider.ToolCall{{Name: "logs", ID: "lookup", Arguments: json.RawMessage(`{}`)}}}, nil
	}
	return provider.TurnResponse{Text: "matched", StopReason: provider.StopEndTurn}, nil
}

func newLearningFixture(t *testing.T) (*learningController, *learningProvider, agent.TurnResult) {
	t.Helper()
	return learningFixture(t, nil)
}

func learningFixture(t *testing.T, store *agent.SessionStore) (*learningController, *learningProvider, agent.TurnResult) {
	t.Helper()
	p := &learningProvider{stubProvider: stubProvider{"mock", "runtime-model"}}
	reg := tool.NewRegistry()
	if err := reg.Register(tool.ToolDef{Name: "logs", InputSchema: json.RawMessage(`{"type":"object"}`), RiskLevel: tool.RiskReadOnly, Handler: func(context.Context, json.RawMessage) (string, error) { return "tool evidence", nil }}); err != nil {
		t.Fatal(err)
	}
	var id string
	if store != nil {
		id = strings.TrimSuffix(filepath.Base(store.Path()), ".jsonl")
	}
	s, err := agent.NewSession(agent.SessionConfig{ID: id, Store: store, SystemPrompt: "steady prefix", Provider: p, Registry: reg, ThinkingLevel: provider.ThinkingMedium, MaxOutputTokens: 7062})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	on, threshold, limit := true, 1, 5000
	c := &learningController{sess: s, catalog: skill.NewCatalog(nil), cfg: harness.LearningConfig{Auto: &on, MinTools: &threshold, MaxOutputTokens: &limit}}
	turn, err := s.RunTurn(t.Context(), "find the missing retry")
	if err != nil {
		t.Fatal(err)
	}
	return c, p, turn
}

func TestM3gBackgroundProposalAndReview(t *testing.T) {
	store, id, err := agent.NewDailyStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	c, p, turn := learningFixture(t, store)
	root := t.TempDir()
	c.reviewRoot, c.workspace = filepath.Join(root, "personal"), root
	m := newTUIModel(tuiConfig{rootCtx: t.Context(), sess: c.sess, learner: c, rootDir: root, learnSkillsDir: filepath.Join(root, "personal"), learnedCasesDir: filepath.Join(root, "cases"), skillCatalog: c.catalog, basePrompt: "steady prefix"})
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	history := c.sess.History()
	updated, cmd := updated.Update(c.finishTurn(turn, nil))
	if cmd == nil || updated.(tuiModel).state != stateIdle || c.automatic(t.Context(), &turn) != nil {
		t.Fatal("blocking or duplicate auto learning")
	}
	updated, _ = updated.Update(runLearningBatch(t, cmd))
	if c.ready == nil || updated.(tuiModel).pendingLearn != c.ready || !updated.(tuiModel).autoConfirm || len(p.requests) != 3 {
		t.Fatal("expected immediate approval preview")
	}
	if len(c.catalog.List()) != 0 {
		t.Fatal("saved before confirmation")
	}
	req := p.requests[2]
	if req.ThinkingLevel != provider.ThinkingMedium || req.MaxTokens != 5000 || req.SystemPrompt != p.requests[1].SystemPrompt || !reflect.DeepEqual(req.Tools, p.requests[1].Tools) || req.DisableToolUse != p.requests[1].DisableToolUse || !reflect.DeepEqual(req.Messages[:len(history)], history) || !reflect.DeepEqual(c.sess.History(), history) {
		t.Fatal("branch drift")
	}
	for _, key := range []tea.KeyMsg{{Type: tea.KeyEnter}, {Type: tea.KeyRunes, Runes: []rune("y"), Paste: true}} {
		updated, _ = updated.Update(key)
		if updated.(tuiModel).state != stateLearnConfirm || len(c.catalog.List()) != 0 {
			t.Fatal("accidental confirmation")
		}
	}
	updated, _ = updated.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if _, err := os.Stat(filepath.Join(root, "personal/job-trace/SKILL.md")); err != nil {
		t.Fatal(err)
	}
	hash, _ := curation.WorkspaceHash(root)
	labels, err := curation.Load(c.reviewRoot, hash, id)
	if err != nil || len(labels) != 1 || labels[0].Kind != curation.Positive || labels[0].TurnStart != 1 || labels[0].SkillVersion == "" {
		t.Fatalf("missing applied label: %+v %v", labels, err)
	}
	if _, ok := c.catalog.Get("job-trace"); !ok || len(p.requests) != 3 || c.sess.TotalUsage().Output != 60 {
		t.Fatal("proposal replay was billed or not installed")
	}
	if c.sess.SystemPrompt() != "steady prefix" || !reflect.DeepEqual(c.sess.History(), history) {
		t.Fatal("existing prefix changed")
	}
	if _, err := c.sess.RunTurn(t.Context(), "next task"); err != nil {
		t.Fatal(err)
	}
	first := p.requests[3]
	if first.SystemPrompt != "steady prefix" || !strings.Contains(first.Messages[len(history)].Content, "job-trace") || first.Messages[len(history)+1].Content != "next task" {
		t.Fatal("missing index delta")
	}
	c.sess.Reset()
	if !strings.Contains(c.sess.SystemPrompt(), "job-trace") {
		t.Fatal("fresh index missing")
	}
}

func TestLearningModeAndAutomaticGuards(t *testing.T) {
	c, p, turn := newLearningFixture(t)
	for _, bad := range []agent.TurnResult{{Answer: "partial", Truncated: true}, {Answer: "stop", StoppedByGuard: true}, {}, {Answer: "denied", DeniedCalls: 1}, {Answer: "blocked", Stats: agent.GuardStats{BlockedCalls: 1}}} {
		if c.automatic(t.Context(), &bad) != nil {
			t.Fatal("unexpected trigger")
		}
	}
	job := c.automatic(t.Context(), &turn)
	if job == nil {
		t.Fatal("expected job")
	}
	c.clear()
	if text := c.receive(job()); text != "" || c.ready != nil || len(p.requests) != 2 {
		t.Fatal("stale job survived")
	}
	*c.cfg.Auto = false
	if c.automatic(t.Context(), &turn) != nil {
		t.Fatal("auto off")
	}
	if _, err := c.manual(t.Context(), "--review"); err == nil {
		t.Fatal("empty review")
	}
	c.sess.SetThinkingLevel(provider.ThinkingLow)
	for _, mode := range []learn.Mode{learn.Independent, learn.Context} {
		run, err := c.manual(t.Context(), "--"+string(mode)+" learn this")
		if err != nil {
			t.Fatal(err)
		}
		r := run()
		req := p.requests[len(p.requests)-1]
		if r.err != nil || r.mode != mode || req.ThinkingLevel != provider.ThinkingLow || (mode == learn.Context) != (len(req.Tools) > 0) || !strings.Contains(learnUsage(r), "80.0%") {
			t.Fatal("runtime configuration or cache display", r)
		}
	}
}

func TestAutomaticSnapshotSurvivesModelChange(t *testing.T) {
	c, original, turn := newLearningFixture(t)
	job := c.automatic(t.Context(), &turn)
	next := &learningProvider{stubProvider: stubProvider{"mock", "next-model"}}
	if err := c.sess.SwitchProvider(next); err != nil {
		t.Fatal(err)
	}
	c.sess.SetThinkingLevel(provider.ThinkingHigh)
	done := make(chan autoResult, 1)
	go func() { done <- job() }()
	if _, err := c.sess.RunTurn(t.Context(), "follow-up"); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if c.receive(r) == "" || len(original.requests) != 3 || original.requests[2].ThinkingLevel != provider.ThinkingMedium || len(next.requests) != 2 || next.requests[0].ThinkingLevel != provider.ThinkingHigh || c.sess.TotalUsage().CacheRead != 800 {
		t.Fatal("background job followed a later turn or lost usage")
	}
	review, err := c.manual(t.Context(), "")
	if err != nil || review().prop != r.prop {
		t.Fatal("bare /learn should reopen automatic suggestion", err)
	}
	manual, err := c.manual(t.Context(), "--context")
	if err != nil || manual().err != nil || len(next.requests) != 3 || next.requests[2].ThinkingLevel != provider.ThinkingHigh {
		t.Fatal("new branch did not use current settings", err)
	}
}

func TestM3hLocalHistoryDisableRollback(t *testing.T) {
	c, p, _ := newLearningFixture(t)
	root := t.TempDir()
	dir, cases := filepath.Join(root, "personal"), filepath.Join(root, "cases")
	job, err := c.manual(t.Context(), "--context")
	if err != nil {
		t.Fatal(err)
	}
	r := job()
	if r.err != nil {
		t.Fatal(r.err)
	}
	m := newTUIModel(tuiConfig{rootCtx: t.Context(), sess: c.sess, learner: c, rootDir: root, learnSkillsDir: dir, learnedCasesDir: cases, skillCatalog: c.catalog, basePrompt: "steady prefix"})
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 38})
	m = updated.(tuiModel)
	key := func(s string) {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
		m = updated.(tuiModel)
	}
	updated, _ = m.Update(tuiLearnDone{prop: r.prop})
	m = updated.(tuiModel)
	key("y")
	count := len(p.requests)
	run := func(args string) {
		t.Helper()
		cmd := m.startLearn(args)
		if cmd == nil {
			t.Fatalf("expected a preview for %s", args)
		}
		updated, _ = m.Update(cmd())
		m = updated.(tuiModel)
		if m.state != stateLearnConfirm {
			t.Fatal("no confirmation", args)
		}
	}
	run("--disable job-trace")
	key("n")
	if len(c.catalog.List()) != 1 {
		t.Fatal("cancelled disable")
	}
	run("--disable job-trace")
	key("y")
	if len(c.catalog.List()) != 0 {
		t.Fatal("stale index after disable")
	}
	run("--rollback job-trace v1")
	key("y")
	if len(c.catalog.List()) != 1 {
		t.Fatal("missing index after rollback")
	}
	if cmd := m.startLearn("--history job-trace"); cmd != nil || !strings.Contains(m.blocks[len(m.blocks)-1].text, "v3") {
		t.Fatal("history not shown")
	}
	for _, arg := range []string{"--history", "--disable job-trace 2", "--rollback job-trace", "--rollback job-trace 0", "--history job-trace -1"} {
		if _, _, err := c.command(t.Context(), arg, dir, cases); err == nil {
			t.Fatal("accepted invalid command", arg)
		}
	}
	c.ready = &learn.Proposal{Action: "merge", SkillName: "job-trace", Blocked: "insufficient evidence"}
	updated, _ = m.Update(tuiLearnDone{prop: c.ready})
	if updated.(tuiModel).pendingLearn != nil || updated.(tuiModel).state != stateIdle {
		t.Fatal("blocked changes offered for approval")
	}
	if len(p.requests) != count {
		t.Fatal("local operations called provider")
	}
	if _, err := c.sess.RunTurn(t.Context(), "after restore"); err != nil {
		t.Fatal(err)
	}
	msgs := p.requests[count].Messages
	notice := msgs[len(msgs)-2].Content
	if strings.Count(notice, "job-trace:") != 1 || strings.Contains(notice, "disabled") {
		t.Fatal("conflicting index updates", notice)
	}
}

func TestAutomaticPreviewDefersAndReopens(t *testing.T) {
	for _, state := range []tuiRunState{stateIdle, stateThinking, stateApproval, stateCompacting, stateModelPicker} {
		t.Run(string(state), func(t *testing.T) {
			c, p, turn := newLearningFixture(t)
			m := newTUIModel(tuiConfig{rootCtx: t.Context(), sess: c.sess, learner: c, rootDir: t.TempDir()})
			update := func(msg tea.Msg) { next, _ := m.Update(msg); m = next.(tuiModel) }
			update(tea.WindowSizeMsg{Width: 120, Height: 32})
			m.state = state
			if state == stateIdle {
				m.input.SetValue("next task")
			}
			if state == stateApproval {
				m.pendingApproval = &tuiApprovalReqMsg{}
			}
			job := c.automatic(t.Context(), &turn)
			update(job())
			if m.pendingLearn != nil || m.state != state || !c.offer {
				t.Fatal("draft interrupted foreground work")
			}
			switch state {
			case stateIdle:
				update(tea.KeyMsg{Type: tea.KeyCtrlL})
			case stateModelPicker:
				update(tea.KeyMsg{Type: tea.KeyEsc})
			case stateCompacting:
				update(tuiCompactDone{})
			default:
				update(c.finishTurn(turn, nil))
			}
			if m.pendingLearn == nil || !m.autoConfirm || m.state != stateLearnConfirm {
				t.Fatal("missing deferred preview")
			}
			update(tea.KeyMsg{Type: tea.KeyEsc})
			update(tea.WindowSizeMsg{Width: 119, Height: 30})
			if m.pendingLearn != nil || m.state != stateIdle || c.ready == nil || len(c.catalog.List()) > 0 {
				t.Fatal("dismissal lost draft or reopened")
			}
			if state == stateIdle && m.input.Value() != "next task" {
				t.Fatal("lost user input")
			}
			update(tea.KeyMsg{Type: tea.KeyCtrlL})
			if m.pendingLearn == nil || len(p.requests) != 3 {
				t.Fatal("cannot reopen locally")
			}
		})
	}
}

func TestResumeAutomaticPreviewAndLineApproval(t *testing.T) {
	store, _, err := agent.NewDailyStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	c, p, turn := learningFixture(t, store)
	root := t.TempDir()
	c.workspace, c.reviewRoot = root, filepath.Join(root, "personal")
	r := c.automatic(t.Context(), &turn)()
	if r.err != nil {
		t.Fatal(r.err)
	}
	c.clear()
	m := newTUIModel(tuiConfig{rootCtx: t.Context(), sess: c.sess, learner: c, rootDir: root, learnSkillsDir: c.reviewRoot})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	if next.(tuiModel).pendingLearn == nil || c.ready == nil {
		t.Fatal("saved draft not shown on resume")
	}
	out, err := os.CreateTemp(root, "ui")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ui := NewTerminalUI(out)
	for _, ans := range []string{"n", "yes"} {
		confirmLearning(bufio.NewScanner(strings.NewReader(ans+"\n")), c, c.catalog, "", root, "", c.reviewRoot, "", c.ready, ui)
		if (c.ready == nil) != (ans == "yes") || len(p.requests) != 3 {
			t.Fatal("line confirmation did not respect decision")
		}
	}
	if len(c.catalog.List()) != 1 {
		t.Fatal("not applied")
	}
}

// A turn can schedule Markdown and learning concurrently. Exercise both jobs
// without treating Bubble Tea's batch envelope as the learning result.
func runLearningBatch(t *testing.T, cmd tea.Cmd) autoResult {
	t.Helper()
	msg := cmd()
	if result, ok := msg.(autoResult); ok {
		return result
	}
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("unexpected turn command %T", msg)
	}
	var result autoResult
	count := 0
	for _, job := range batch {
		switch v := job().(type) {
		case autoResult:
			result = v
			count++
		case tuiMarkdown:
		default:
			t.Fatalf("unexpected job result %T", v)
		}
	}
	if count != 1 {
		t.Fatalf("expected one background review, got %d", count)
	}
	return result
}
