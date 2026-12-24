package rsi

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// FinalReport is an offline paired measurement. The two deterministic arms
// share all model responses; only the reserve policy may stop at the draft.
type FinalReport struct {
	TrainingOnly bool                   `json:"training_only"`
	Collected    Cost                   `json:"collected"`
	Stages       map[string]*finalStage `json:"stages"`
}

type finalStage struct {
	Draft    finalArm `json:"draft"`
	Located  finalArm `json:"located"`
	After    finalArm `json:"after"`
	Filled   finalArm `json:"filled"`
	Reserved finalArm `json:"reserved"`
	Skipped  int      `json:"skipped_reviews"`
	Gain     int      `json:"gain_vs_located"`
	Hurt     int      `json:"hurt_vs_located"`
}

type finalArm struct {
	Pairs    int            `json:"pairs"`
	Passed   int            `json:"passed"`
	Steps    int            `json:"model_steps"`
	Guards   int            `json:"guard_stops"`
	Content  *contentChange `json:"content,omitempty"`
	Cost     Cost           `json:"cost"`
	Verified int            `json:"verified"`
	Changes  int            `json:"changes"`
	Refills  int            `json:"refills"`
	Reads    int            `json:"reads"`
	Lines    int            `json:"requested_lines"`
}

func CheckFinal(ctx context.Context, name string, trainingOnly bool) (*FinalReport, error) {
	report := &FinalReport{TrainingOnly: trainingOnly, Stages: map[string]*finalStage{}}
	run, err := confirmReview(ctx, EvolutionOptions{}, name, "", "", "", true, false, io.Discard, report)
	if err != nil {
		return nil, err
	}
	report.Collected = run.Total
	return report, nil
}

func (a *finalArm) record(ctx context.Context, t TaskSpec, draft, row TrialResult, check review.OutcomeCheck, stage int) (bool, error) {
	passed := row.Grade.Passed
	if check.Changed {
		if t.Grader.Kind != "regex" || needsWorkspace(t.Grader) {
			return false, fmt.Errorf("expected an answer-only grader")
		}
		verified := Grade(ctx, t.Grader, "", check.Answer)
		if verified.Error != "" {
			return false, fmt.Errorf("cannot score checked list")
		}
		passed = verified.Passed
		a.Changes++
	}
	if passed {
		a.Passed++
	}
	if check.Verified {
		a.Verified++
	}
	if check.Calls > 0 {
		a.Refills++
	}
	a.Reads += check.Calls
	a.Lines += check.Lines
	a.Pairs++
	a.Steps += row.Steps
	if row.StoppedByGuard {
		a.Guards++
	}
	a.Cost = cost(a.Cost.Usage.Add(row.Usage))
	if stage < 2 {
		if a.Content == nil {
			a.Content = new(contentChange)
		}
		a.Content.add(draft.Answer, check.Answer, t.Grader)
	}
	return passed, nil
}

// Only trusted built-in readers are registered. A gap in a saved artifact
// uses its original handle. A source gap uses the hash-verified fixture.
func finalRegistry(t TaskSpec, row TrialResult) (*tool.Registry, error) {
	reg := tool.NewRegistry()
	if t.ToolFree || !t.ReadOnly || t.FixtureDir == "" {
		return reg, nil
	}
	if err := reg.Register(tool.NewReadFileTool(ResolveFixtureDir(t, ""))); err != nil {
		return nil, err
	}
	if row.ArtifactsDir != "" {
		dir := row.ArtifactsDir
		session := strings.TrimSuffix(filepath.Base(row.TracePath), ".jsonl")
		expected := filepath.Join(filepath.Dir(filepath.Dir(row.TracePath)), "artifacts", session)
		fi, err := os.Lstat(dir)
		if err != nil || !fi.IsDir() || row.SessionID != session || filepath.Dir(dir) != expected {
			return nil, fmt.Errorf("missing or mismatched artifact directory")
		}
		store, err := tool.NewPersistentArtifactStore(dir)
		if err != nil {
			return nil, err
		}
		if err = reg.Register(tool.NewReadArtifactTool(store)); err != nil {
			return nil, err
		}
	}
	return reg, nil
}

func finalMessages(row TrialResult) ([]provider.Message, bool, error) {
	events, err := agent.LoadAllSessionEvents(row.TracePath)
	if err != nil {
		return nil, false, err
	}
	var messages []provider.Message
	for _, e := range events {
		if e.Message != nil {
			messages = append(messages, *e.Message)
		}
	}
	// Never splice a continuation prefix or reinterpret a forced answer.
	ok := !row.StoppedByGuard && len(messages) > 0 && messages[len(messages)-1].Role == provider.RoleAssistant && messages[len(messages)-1].Content == row.Answer
	return messages, ok, nil
}

func (s *finalStage) add(ctx context.Context, t TaskSpec, x, y TrialResult, limit, stage int) error {
	original := review.OutcomeCheck{Answer: x.Answer}
	located := review.OutcomeCheck{Answer: y.Answer}
	early := original
	if x.TracePath != y.TracePath && limit-x.Steps <= 2 {
		messages, ok, err := finalMessages(x)
		if err != nil {
			return err
		}
		if ok {
			early = review.CheckBeforeReview(ctx, t.Prompt, x.Answer, messages, limit-x.Steps)
		}
	}
	after, filled := located, located
	messages, ok, err := finalMessages(y)
	if err != nil {
		return err
	}
	if ok {
		after = review.VerifyOutcomes(ctx, t.Prompt, y.Answer, messages, nil)
		filled = after
		if !after.Verified && !t.ToolFree {
			reg, e := finalRegistry(t, y)
			if e != nil {
				return e
			}
			filled = review.VerifyOutcomes(ctx, t.Prompt, y.Answer, messages, reg)
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// Decide on the early exit solely from the shared draft, before grading.
	last, selected := y, filled
	if early.Changed {
		last, selected = x, early
		s.Skipped++
	}
	for _, arm := range []struct {
		a     *finalArm
		row   TrialResult
		check review.OutcomeCheck
	}{
		{&s.Draft, x, original}, {&s.Located, y, located}, {&s.After, y, after}, {&s.Filled, y, filled}, {&s.Reserved, last, selected},
	} {
		passed, e := arm.a.record(ctx, t, x, arm.row, arm.check, stage)
		if e != nil {
			return e
		}
		if arm.a == &s.Reserved && passed != y.Grade.Passed {
			if passed {
				s.Gain++
			} else {
				s.Hurt++
			}
		}
	}
	return nil
}
