package learn

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestContextKeepsRawPrefixAcrossRepair(t *testing.T) {
	p := &stubProvider{replies: []string{"broken", `{"action":"skip","skip_reason":"nothing new"}`}}
	history := []provider.Message{
		provider.NewUserMessage("where is my task?"),
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "x", Name: "lookup"}}, ProviderMeta: &provider.ProviderMeta{ResponseID: "abc"}},
		provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "x", ToolName: "lookup", Content: strings.Repeat("event", 6000) + "last-event"}}),
		{Role: provider.RoleAssistant, Content: "verified-resolution"},
		provider.NewUserMessage("reserved"),
	}
	base := provider.TurnRequest{SystemPrompt: "original", Messages: history[:4], Tools: []provider.ToolSpec{{Name: "z"}, {Name: "a"}}, WebSearch: true, ThinkingLevel: provider.ThinkingMedium, MaxTokens: 4251, OnDelta: func(provider.StreamDelta) { t.Error("no stream") }}
	prop, u, err := Distill(t.Context(), p, base, nil, "focus on evidence", Context)
	if err != nil || prop.Action != "skip" || len(p.reqs) != 2 || u.Output != 160 {
		t.Fatal(prop, u, err)
	}
	for _, r := range p.reqs {
		if r.SystemPrompt != base.SystemPrompt || !reflect.DeepEqual(r.Tools, base.Tools) || r.DisableToolUse || r.WebSearch || r.OnDelta != nil || r.ThinkingLevel != base.ThinkingLevel || r.MaxTokens != base.MaxTokens {
			t.Fatal("profile changed")
		}
		if len(r.Messages) != 5 || !reflect.DeepEqual(r.Messages[:4], history[:4]) || history[4].Content != "reserved" {
			t.Fatal("prefix changed")
		}
		note := r.Messages[4].Content
		if !strings.Contains(note, "focus on evidence") || strings.Contains(note, "verified-resolution") || strings.Contains(note, "Session Transcript") {
			t.Fatal("unexpected learning tail")
		}
	}
	if strings.Contains(p.reqs[0].Messages[4].Content, "Format Repair") {
		t.Fatal("modified previous request")
	}
}

func TestIndependentUsesConfiguredProfile(t *testing.T) {
	p := &stubProvider{reply: `{"action":"skip"}`}
	base := provider.TurnRequest{SystemPrompt: "session", Messages: []provider.Message{provider.NewUserMessage("a fact")}, Tools: []provider.ToolSpec{{Name: "test"}}, ThinkingLevel: provider.ThinkingLow, MaxTokens: 1234}
	_, _, err := Distill(t.Context(), p, base, nil, "", Independent)
	r := p.lastReq
	if err != nil || len(r.Messages) != 1 || !strings.Contains(r.Messages[0].Content, "USER: a fact") || len(r.Tools) != 0 || r.SystemPrompt != learnSystemPrompt || r.ThinkingLevel != base.ThinkingLevel || r.MaxTokens != 1234 {
		t.Fatal(err, r)
	}
}

func TestMissingMergeBodyNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(strings.Repeat("a", maxExistingBody+1)), 0600); err != nil {
		t.Fatal(err)
	}
	p := &stubProvider{reply: `{"action":"merge","skill_name":"old","description":"rule","markdown_body":"replace"}`}
	_, _, err := Distill(t.Context(), p, provider.TurnRequest{}, []skill.Skill{{Name: "old", AbsPath: path}}, "old", Context)
	if err == nil || len(p.reqs) != 1 {
		t.Fatal("unsafe incomplete merge")
	}
}

type rejectedProvider struct {
	stubProvider
	stop provider.StopReason
}

func (p *rejectedProvider) Complete(context.Context, provider.TurnRequest) (provider.TurnResponse, error) {
	return provider.TurnResponse{Text: `{"action":"skip"}`, StopReason: p.stop, Usage: provider.NormalizedUsage{CacheRead: 312}}, nil
}

func TestDisabledToolsAndTruncationFailClosed(t *testing.T) {
	for _, stop := range []provider.StopReason{provider.StopToolUse, provider.StopMaxTokens} {
		prop, u, err := Distill(t.Context(), &rejectedProvider{stop: stop}, provider.TurnRequest{}, nil, "test", Context)
		if err == nil || prop != nil || u.CacheRead != 312 {
			t.Fatal("should reject partial or tool response", stop)
		}
	}
}

func TestSignals(t *testing.T) {
	var parallel Signals
	batch := provider.NewToolResultsMessage([]provider.ToolResult{{ToolName: "read", IsError: true}, {ToolName: "read"}})
	if parallel.Observe([]provider.Message{batch}, 6, false) != "" {
		t.Fatal("parallel results do not demonstrate recovery")
	}
	var s Signals
	results := func(failed bool) []provider.Message {
		return []provider.Message{provider.NewToolResultsMessage([]provider.ToolResult{{ToolName: "lookup", IsError: failed}})}
	}
	if s.Observe(results(true), 5, true) != "" || s.Observe(results(false), 5, false) != "tool recovery" {
		t.Fatal("retry")
	}
	s = Signals{}
	if s.Observe(nil, 2, true) != "" || s.Observe(results(false), 2, false) != "" || s.Observe(nil, 2, true) != "before compaction" || s.Observe(results(false), 2, false) != "multi-step investigation" {
		t.Fatal("investigation")
	}
}

func TestRejectStaleProposal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trace", "SKILL.md")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(content string) {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first version")
	p := &stubProvider{reply: `{"action":"create","skill_name":"trace","description":"trace a job","changes":[{"kind":"add","text":"Check logs","scope":"jobs","reason":"log collected","quote":"trace suggests logs"}]}`}
	existing := []skill.Skill{{Name: "trace", AbsPath: path}}
	prop, _, err := Distill(t.Context(), p, provider.TurnRequest{}, existing, "trace suggests logs", Context)
	if err != nil || prop.Action != "merge" {
		t.Fatal(prop, err)
	}
	write("new version")
	for _, candidate := range []*Proposal{prop, {Action: "create", SkillName: "trace"}} {
		if _, err := Apply(dir, "", candidate); err == nil {
			t.Fatal("stale write allowed")
		}
	}
	if buf, err := os.ReadFile(path); err != nil || string(buf) != "new version" {
		t.Fatal(string(buf), err)
	}
	write("first version")
	if _, err := Apply(dir, "", prop); err != nil {
		t.Fatal(err)
	}
}

func TestReviewIncludesFullProposedContent(t *testing.T) {
	p := &Proposal{Action: "merge", MarkdownBody: strings.Repeat("review\n", 30) + "last step", DiffPreview: []string{"+ first"}, AbstractCase: &LearnedCase{Checklist: []string{"verify condition"}}}
	preview := FormatPreview(p, "")
	for _, want := range []string{"+ first", "last step", "verify condition"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("approval preview omitted %q", want)
		}
	}
}

func TestReviewDraftCannotSubstantiateLesson(t *testing.T) {
	h := []provider.Message{
		provider.NewUserMessage("find missing items"),
		provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "e", Name: "list"}}}, provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "e", ToolName: "list", Content: "observed item"}}),
		{Role: provider.RoleAssistant, Content: "draft assertion"},
		provider.NewUserMessage("review hint"),
		{Role: provider.RoleAssistant, Content: "revised assertion"},
	}
	opts := ReviewOptions{Automatic: true, Synthetic: map[int]bool{4: true}}
	for _, q := range []string{"draft assertion", "review hint", "revised assertion"} {
		if opts.evidence(h, "", q) != "" {
			t.Fatal("self-confirmation", q)
		}
	}
	if opts.evidence(h, "", "observed item") == "" {
		t.Fatal("lost source")
	}
	if strings.Contains(formatHistoryForLearn(h, opts.Synthetic), "USER: review hint") {
		t.Fatal("independent mode promoted hook to user")
	}
	prompt, _ := buildLearnPrompt(h, nil, "", nil, Context, opts)
	if !strings.Contains(prompt, "Audit your own mistakes") || strings.Contains(prompt, "draft assertion") {
		t.Fatal("missing audit or repeated transcript")
	}
}

type truncatedFirst struct{ stubProvider }

func (p *truncatedFirst) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	resp, err := p.stubProvider.Complete(ctx, req)
	if len(p.reqs) == 1 {
		resp.StopReason = provider.StopMaxTokens
	}
	return resp, err
}

func TestTruncationLimitDoesNotLeakToLaterStages(t *testing.T) {
	p := &truncatedFirst{stubProvider{replies: []string{"partial", initialTask, `{"proposals":[],"skip_reason":"nothing new"}`, noGaps}}}
	req := sampleReq()
	req.MaxTokens = 1000
	_, _, err := DistillBatch(t.Context(), p, req, nil, "", Context, ReviewOptions{RetryMaxTokens: 2000})
	if err != nil || len(p.reqs) != 4 {
		t.Fatal(err, len(p.reqs))
	}
	for i, want := range []int{1000, 2000, 1000, 1000} {
		if p.reqs[i].MaxTokens != want {
			t.Fatalf("request %d got %d", i, p.reqs[i].MaxTokens)
		}
	}
}
