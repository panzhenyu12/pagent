package gatetests

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/harness/substrate"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type faulty struct {
	hooks.NoopPipeline
	release chan struct{}
}

func (f faulty) BeforeModelCall(context.Context, hooks.ModelCallView) hooks.ModelCallAdvice {
	panic("secret panic")
}
func (f faulty) BeforeComplete(context.Context, hooks.CompleteView) hooks.CompleteAdvice {
	<-f.release
	return hooks.CompleteAdvice{BouncePrompt: "too late"}
}

func TestPanicAndUncooperativeTimeout(t *testing.T) {
	p := &policy{answers: []provider.TurnResponse{text("ok")}}
	release := make(chan struct{})
	defer close(release)
	s, path := session(t, agent.SessionConfig{Provider: p, Pipeline: faulty{release: release}})
	start := time.Now()
	res, err := s.RunTurn(context.Background(), "query")
	if err != nil || res.Answer != "ok" || time.Since(start) > 2500*time.Millisecond {
		t.Fatal(res, err)
	}
	events, err := agent.LoadAllSessionEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	failures := map[string]string{}
	for _, e := range events {
		if e.Type == agent.EventHook {
			failures[e.Hook] = e.HookFailure
		}
	}
	if failures["BeforeModelCall"] != "panic" || failures["BeforeComplete"] != "context deadline exceeded" {
		t.Fatal(failures)
	}
}

type extension struct {
	hooks.NoopPipeline
	n       atomic.Int32
	reviews atomic.Int32
}

func (x *extension) RegisterExtraTools(r hooks.ToolRegistrar) {
	for _, name := range []string{"zz", "aa"} {
		_ = r.Register(hooks.ExtraTool{Name: name, InputSchema: `{"type":"object"}`, Run: func(_ context.Context, _ string) (string, error) {
			x.n.Add(1)
			return strings.Repeat(name+"\n", 140), nil
		}})
	}
}
func (x *extension) PostProcessToolOutput(_ context.Context, v hooks.ToolOutputView) string {
	if v.ToolName == "xt_zz" {
		return "lost handle"
	}
	if v.IsError {
		return "error"
	}
	return v.ArtifactID + " " + strings.Repeat("输出", 8000)
}
func (x *extension) BeforeComplete(context.Context, hooks.CompleteView) hooks.CompleteAdvice {
	x.reviews.Add(1)
	return hooks.CompleteAdvice{}
}
func TestParallelGuardedExtensionsAndApproval(t *testing.T) {
	for _, mode := range []agent.ApprovalMode{agent.ModeReadOnly, agent.ModeYOLO} {
		t.Run(string(mode), func(t *testing.T) {
			x := &extension{}
			reg := tool.NewRegistry()
			store, err := tool.NewArtifactStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			p := &policy{answers: []provider.TurnResponse{calls("xt_zz", "xt_aa", "unknown"), text("ok")}}
			s, _ := session(t, agent.SessionConfig{Provider: p, Pipeline: x, Registry: reg, Artifacts: store, ApprovalMode: mode})
			if got := strings.Join(reg.Names(), ","); got != "xt_aa,xt_zz" {
				t.Fatal(got)
			}
			if _, err := s.RunTurn(context.Background(), "tools"); err != nil {
				t.Fatal(err)
			}
			results := p.requests[1].Messages[2].ToolResults
			for i, r := range results {
				if r.CallID != string(rune('a'+i)) {
					t.Fatal("order")
				}
			}
			if mode == agent.ModeReadOnly {
				if x.n.Load() != 0 || !results[0].IsError || !strings.Contains(results[0].Content, "read_only_mode") {
					t.Fatal("approval bypass")
				}
				return
			}
			if x.n.Load() != 2 || len(results) != 3 || !results[2].IsError || results[2].Content != "error" {
				t.Fatal("lost result flags")
			}
			if !strings.Contains(results[0].Content, "saved as artifact_id=") {
				t.Fatal("lost preview")
			}
			body := results[1].Content
			if len(body) > 12288 || !utf8.ValidString(body) || !strings.HasPrefix(body, "art_") {
				t.Fatal("unsafe transformed text")
			}
			id, _, _ := strings.Cut(body, " ")
			saved, err := store.ReadLines(id, 1, 3)
			if err != nil || !strings.Contains(saved, "1: aa") {
				t.Fatal("artifact was overwritten", err)
			}
		})
	}
}
func TestNoReviewOnGuardFinish(t *testing.T) {
	x := &extension{}
	p := &policy{answers: []provider.TurnResponse{calls("unknown"), text("stop")}}
	s, _ := session(t, agent.SessionConfig{Provider: p, Pipeline: x, DisableExtraTools: true, GuardConfig: agent.LoopGuardConfig{MaxSteps: 1}})
	result, err := s.RunTurn(context.Background(), "query")
	if err != nil || !result.StoppedByGuard || x.reviews.Load() != 0 || !p.requests[1].DisableToolUse || len(p.requests[0].Tools) != 0 {
		t.Fatal(result, err)
	}
}

type badExtensionError struct{}

func (badExtensionError) Error() string { panic("must not escape") }

type failingExtension struct{ hooks.NoopPipeline }

func (failingExtension) RegisterExtraTools(r hooks.ToolRegistrar) {
	_ = r.Register(hooks.ExtraTool{Name: "fail", InputSchema: "{}", Run: func(context.Context, string) (string, error) { return "", badExtensionError{} }})
}
func TestExtensionErrorIsContained(t *testing.T) {
	store, err := tool.NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &policy{answers: []provider.TurnResponse{calls("xt_fail"), text("done")}}
	s, _ := session(t, agent.SessionConfig{Provider: p, Pipeline: failingExtension{}, Artifacts: store, ApprovalMode: agent.ModeYOLO})
	if _, err := s.RunTurn(context.Background(), "run"); err != nil {
		t.Fatal(err)
	}
	r := p.requests[1].Messages[2].ToolResults[0]
	if !r.IsError || !strings.Contains(r.Content, "extension tool failed") {
		t.Fatal(r)
	}
}

type keep struct{ hooks.NoopPipeline }

func (keep) BeforeModelCall(_ context.Context, v hooks.ModelCallView) hooks.ModelCallAdvice {
	return hooks.ModelCallAdvice{AppendUserNotes: "note"}
}
func (keep) BeforeCompact(context.Context, hooks.CompactView) hooks.CompactAdvice {
	return hooks.CompactAdvice{SummaryDirectives: "keep deadlines", ProtectRecentTurns: 2}
}
func TestProtectWholeTurnsIncludingHookNotes(t *testing.T) {
	p := &policy{answers: []provider.TurnResponse{text("one"), text("two"), text("three"), text("summary")}}
	s, path := session(t, agent.SessionConfig{Provider: p, Pipeline: keep{}, Compaction: agent.CompactionConfig{KeepRecentMessages: 1}})
	for i := 1; i <= 3; i++ {
		if _, err := s.RunTurn(context.Background(), fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	result, err := s.Compact(context.Background())
	if err != nil || result.DroppedCount != 3 || len(result.NewHistory) != 8 || result.NewHistory[2].Content != "2" || !strings.Contains(p.requests[3].SystemPrompt, "keep deadlines") {
		t.Fatal(result, err)
	}
	evs, err := agent.LoadAllSessionEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if evs[len(evs)-1].SnapshotOrigins[3] != agent.OriginHook {
		t.Fatal("lost hook tag")
	}
}
func TestSkillCatalogConfinement(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "one")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(file, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	cat := skill.NewCatalog([]skill.Skill{{Name: "one", AbsPath: file}})
	read := substrate.ReadSkill(cat, []string{root})
	args := json.RawMessage(`{"name":"one"}`)
	if s, err := read.Handler(context.Background(), args); err != nil || !strings.Contains(s, "ok") {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(target, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, file); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Handler(context.Background(), args); err == nil {
		t.Fatal("followed symlink")
	}
}
func TestCapsOnHarnessOverrides(t *testing.T) {
	dir := t.TempDir()
	data := `{"schema_version":1,"guard":{"max_steps":999,"max_repeat_calls":55,"max_weighted_budget":9000000},"output_guard":{"max_bytes":900000,"max_lines":10000},"max_output_tokens":90000,"max_continuations":10,"tool_timeout_seconds":500}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := harness.LoadDir(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	c := h.Config
	if *c.Guard.MaxSteps != 150 || *c.Guard.MaxRepeatCalls != 4 || *c.Guard.MaxWeightedBudget != 5000000 || *c.OutputGuard.MaxBytes != 12288 || *c.OutputGuard.MaxLines != 120 || *c.ToolTimeoutSecs != 30 || *c.MaxContinuations != 2 || c.EvalOutputTokens(0) != 65536 || c.EvalOutputTokens(1024) != 1024 {
		t.Fatal("caps missing")
	}
}

type passive struct{ hooks.NoopPipeline }

func TestNoopMatchesUnmodifiedRequest(t *testing.T) {
	var reference string
	// A nil pipeline runs the installed candidate, which may legitimately
	// add tools or advice. Compare two explicit no-op implementations here.
	for i, pipe := range []hooks.Pipeline{hooks.NoopPipeline{}, passive{}} {
		p := &policy{answers: []provider.TurnResponse{calls("unknown"), text("done")}}
		s, _ := session(t, agent.SessionConfig{Provider: p, Pipeline: pipe, SystemPrompt: "stable"})
		r, err := s.RunTurn(context.Background(), "input")
		if err != nil || r.Answer != "done" {
			t.Fatal(r, err)
		}
		var wire strings.Builder
		for _, req := range p.requests {
			wire.WriteString(req.SystemPrompt)
			for _, part := range []any{req.Tools, req.Messages} {
				data, err := json.Marshal(part)
				if err != nil {
					t.Fatal(err)
				}
				wire.Write(data)
			}
		}
		if i == 0 {
			reference = wire.String()
		} else if wire.String() != reference {
			t.Fatal("noop changed model inputs")
		}
	}
}

func TestDefaultPipelineRegistration(t *testing.T) {
	// Exercise the real factory in both CLI and read-only evaluator modes.
	for _, disabled := range []bool{false, true} {
		var reference string
		for i, pipe := range []hooks.Pipeline{nil, hooks.NewPipeline()} {
			store, err := tool.NewArtifactStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			reg := tool.NewRegistry()
			p := &policy{answers: []provider.TurnResponse{text("done"), text("done"), text("done")}}
			s, _ := session(t, agent.SessionConfig{Provider: p, Registry: reg, Pipeline: pipe, Artifacts: store, DisableExtraTools: disabled})
			if disabled && len(reg.Names()) != 0 {
				t.Fatal("extra tool escaped disabled mode")
			}
			if _, err := s.RunTurn(context.Background(), "input"); err != nil {
				t.Fatal(err)
			}
			req := p.requests[0]
			wire, err := json.Marshal([]any{req.SystemPrompt, req.Tools, req.Messages})
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				reference = string(wire)
			} else if string(wire) != reference {
				t.Fatal("default pipeline differs from explicit factory")
			}
		}
	}
}

type duplicateTools struct{ hooks.NoopPipeline }

func (duplicateTools) RegisterExtraTools(r hooks.ToolRegistrar) {
	for _, name := range []string{"z", "xt_z"} {
		_ = r.Register(hooks.ExtraTool{Name: name, InputSchema: "{}", Run: func(context.Context, string) (string, error) { return "", nil }})
	}
}
func TestDuplicateRegistrationIsAtomic(t *testing.T) {
	reg := tool.NewRegistry()
	if _, err := agent.NewSession(agent.SessionConfig{Registry: reg, Provider: &policy{}, Pipeline: duplicateTools{}}); err == nil || len(reg.Names()) != 0 {
		t.Fatal("partial registration", err)
	}
}

func TestReviewCannotSpendBeyondGuard(t *testing.T) {
	p := &policy{answers: []provider.TurnResponse{text("final")}}
	s, _ := session(t, agent.SessionConfig{Provider: p, Pipeline: review{}, GuardConfig: agent.LoopGuardConfig{MaxSteps: 1}})
	res, err := s.RunTurn(context.Background(), "q")
	if err != nil || res.Answer != "final" || len(p.requests) != 1 {
		t.Fatal(err, res)
	}
}
