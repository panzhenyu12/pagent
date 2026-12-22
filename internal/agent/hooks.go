package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Limit outstanding workers even if an extension ignores cancellation. Go
// cannot forcibly terminate a goroutine. Never give it a mutable session view.
var hookWorkers = make(chan struct{}, 32)

func invoke[T any](ctx context.Context, s *Session, name string, fn func(context.Context) T) (T, bool) {
	var zero T
	if ctx.Err() != nil {
		return zero, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	select {
	case hookWorkers <- struct{}{}:
	default:
		s.hookFailure(name, "busy")
		return zero, false
	}
	type reply struct {
		value T
		ok    bool
	}
	done := make(chan reply, 1)
	go func() {
		var r reply
		defer func() {
			if recover() != nil {
				r = reply{}
			}
			<-hookWorkers
			done <- r
		}()
		r.value = fn(ctx)
		r.ok = true
	}()
	select {
	case r := <-done:
		if ctx.Err() == nil {
			if !r.ok {
				s.hookFailure(name, "panic")
			}
			return r.value, r.ok
		}
	case <-ctx.Done():
	}
	s.hookFailure(name, ctx.Err().Error())
	return zero, false
}

// Never copy panic values, prompts or untrusted tool text into diagnostics.
func (s *Session) hookFailure(name, why string) {
	if s.store != nil {
		_ = s.store.Append(SessionEvent{Type: EventHook, Hook: name, HookFailure: why, HarnessFingerprint: s.harnessFP})
	}
}

type registrar struct {
	mu      sync.Mutex
	tools   []hooks.ExtraTool
	invalid bool
	closed  bool
}

var extraName = regexp.MustCompile(`^xt_[A-Za-z0-9_]{1,61}$`)

func (r *registrar) Register(d hooks.ExtraTool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("registration closed")
	}
	d.Name = "xt_" + strings.TrimPrefix(d.Name, "xt_")
	if !extraName.MatchString(d.Name) || d.Run == nil || len(r.tools) >= 16 || len(d.Description) > 2048 || len(d.InputSchema) > 8192 || !json.Valid([]byte(d.InputSchema)) || !strings.HasPrefix(strings.TrimSpace(d.InputSchema), "{") {
		r.invalid = true
		return fmt.Errorf("invalid extension tool")
	}
	r.tools = append(r.tools, d)
	return nil
}

// ReviewPrompt is shared by the opt-in CLI and paired diagnostics. Empty
// guidance is the generic control. No task, grader or policy is interpolated.
func ReviewPrompt(rule string) string {
	return strings.TrimSpace("Review your draft once against the request and available evidence. Use only read-only checks. Correct supported mistakes, keep correct parts, and return just the final answer in the requested format. " + strings.TrimSpace(rule))
}

type reviewPipeline struct {
	hooks.Pipeline
	note string
}

func (p reviewPipeline) BeforeComplete(_ context.Context, v hooks.CompleteView) hooks.CompleteAdvice {
	if v.Bounces != 0 || strings.TrimSpace(v.Answer) == "" {
		return hooks.CompleteAdvice{}
	}
	return hooks.CompleteAdvice{BouncePrompt: p.note}
}

func (s *Session) setupHooks(cfg SessionConfig) error {
	note := strings.TrimSpace(cfg.SelfReviewPrompt)
	if cfg.ReviewDevelopment {
		if cfg.ReviewOnDemand || note != "" || cfg.OnDelta != nil {
			return fmt.Errorf("development review requires a separate non-streamed turn")
		}
		s.reviewDevelopment = true
	}
	if cfg.ConflictGate != "" && (cfg.ConflictGate != "rows" && cfg.ConflictGate != "contract" && cfg.ConflictGate != "filtered" && cfg.ConflictGate != "outcomes" && cfg.ConflictGate != "outcome-pages" || !cfg.ReviewOnDemand || note == "") {
		return fmt.Errorf("conflict review requires on-demand guidance")
	}
	if cfg.VerifyOutcomes {
		if cfg.ConflictGate != "outcome-pages" || !strings.Contains(note, OutcomeEvidence) || cfg.OnDelta != nil {
			return fmt.Errorf("outcome verification requires a non-streamed on-demand located review")
		}
		s.verifyOutcomes = true
	}
	s.conflictGate = cfg.ConflictGate
	if cfg.ReviewOnDemand {
		s.reviewOnDemand = true
		if note == "" {
			note = ReviewPrompt(EvidenceRule)
		}
	}
	if len(note) > 4096 {
		return fmt.Errorf("self-review prompt exceeds BeforeComplete limit")
	}
	p := cfg.Pipeline
	if p == nil {
		var ok bool
		p, ok = invoke(context.Background(), s, "NewPipeline", func(context.Context) hooks.Pipeline { return hooks.NewPipeline() })
		if !ok || p == nil {
			return nil
		}
	}
	if note != "" {
		s.selfReview = true
		p = reviewPipeline{p, note}
	}
	if _, noop := p.(hooks.NoopPipeline); noop {
		return nil
	}
	s.pipeline = p
	if cfg.DisableExtraTools {
		return nil
	}
	r := &registrar{}
	_, ok := invoke(context.Background(), s, "RegisterExtraTools", func(context.Context) struct{} { p.RegisterExtraTools(r); return struct{}{} })
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if !ok {
		return nil
	}
	if r.invalid {
		return fmt.Errorf("invalid extension tool registration")
	}
	sort.Slice(r.tools, func(i, j int) bool { return r.tools[i].Name < r.tools[j].Name })
	for i, d := range r.tools {
		if _, exists := s.registry.Get(d.Name); exists || i > 0 && r.tools[i-1].Name == d.Name {
			return fmt.Errorf("duplicate extension tool %q", d.Name)
		}
	}
	if len(r.tools) > 0 && s.artifacts == nil {
		return fmt.Errorf("extension tools require an artifact store")
	}
	for _, d := range r.tools {
		def := tool.ToolDef{Name: d.Name, Description: d.Description, InputSchema: json.RawMessage(d.InputSchema), RiskLevel: tool.RiskSideEffect}
		def.Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			type response struct {
				text   string
				failed bool
			}
			input := string(args)
			res, ok := invoke(ctx, s, "ExtraTool", func(ctx context.Context) response {
				v, err := d.Run(ctx, input)
				// Never invoke extension-defined error methods outside the timeout.
				return response{v, err != nil}
			})
			if !ok {
				return "", fmt.Errorf("extension tool interrupted")
			}
			if res.failed {
				return "", fmt.Errorf("extension tool failed")
			}
			return res.text, nil
		}
		if err := s.registry.RegisterWithGuard(def, s.artifacts, s.outputGuard); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) beforeModel(ctx context.Context, step int, req *provider.TurnRequest) error {
	if s.pipeline == nil {
		return nil
	}
	view := hooks.ModelCallView{Step: step, TurnStart: step == 1, DisableToolUse: req.DisableToolUse, Provider: s.provider.Name(), Model: s.provider.Model(), UserInput: s.turnInput}
	advice, ok := invoke(ctx, s, "BeforeModelCall", func(ctx context.Context) hooks.ModelCallAdvice { return s.pipeline.BeforeModelCall(ctx, view) })
	if !ok || req.DisableToolUse {
		return nil
	} // never change a guard-stop request
	note := strings.TrimSpace(advice.AppendUserNotes)
	if note == "" || len(note) > 4096 {
		return nil
	}
	msg := provider.NewUserMessage(note)
	if err := s.appendTaggedMessage(msg, messageTag{origin: OriginHook, originSubtype: SubtypeBeforeModel}); err != nil {
		return err
	}
	req.Messages = append(req.Messages, msg)
	return nil
}

func (s *Session) reviewAnswer(ctx context.Context, step, bounces int, answer string) string {
	if s.pipeline == nil || bounces >= 2 {
		return ""
	}
	view := hooks.CompleteView{Step: step, Bounces: bounces, UserInput: s.turnInput, Answer: answer}
	a, ok := invoke(ctx, s, "BeforeComplete", func(c context.Context) hooks.CompleteAdvice { return s.pipeline.BeforeComplete(c, view) })
	if !ok || len(a.BouncePrompt) > 4096 {
		return ""
	}
	return strings.TrimSpace(a.BouncePrompt)
}

var artifactMarker = regexp.MustCompile(`^\[output truncated:[^\n]*saved as artifact_id="(art_[0-9]+_[a-f0-9]+)"\]`)

func (s *Session) postProcess(ctx context.Context, result provider.ToolResult) provider.ToolResult {
	if s.pipeline == nil {
		return result
	}
	view := hooks.ToolOutputView{ToolName: result.ToolName, Content: result.Content, IsError: result.IsError}
	if match := artifactMarker.FindStringSubmatch(result.Content); match != nil {
		view.ArtifactID = match[1]
	}
	replacement, ok := invoke(ctx, s, "PostProcessToolOutput", func(c context.Context) string { return s.pipeline.PostProcessToolOutput(c, view) })
	if !ok || strings.TrimSpace(replacement) == "" {
		return result
	}
	replacement = tool.LimitHookOutput(replacement, s.outputGuard)
	if view.ArtifactID != "" && !strings.Contains(replacement, view.ArtifactID) {
		return result
	}
	result.Content = replacement
	return result
}
