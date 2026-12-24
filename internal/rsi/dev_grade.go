package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

type devPoint struct {
	pass, content, code, claim, stale, missing, failed, narrow bool
	steps                                                      int
	usage                                                      provider.NormalizedUsage
}
type devPair struct {
	before, after            devPoint
	bounce, guard, truncated bool
}
type devStats struct {
	Pairs, Before, After, ContentErrors, Repaired, Regressions, FalseBefore, FalseAfter int
	CodeBefore, CodeAfter, StaleBefore, MissingBefore, FailedBefore, NarrowBefore       int
	Triggered, Guards, Truncated, StepsBefore, StepsAfter                               int
	Base, Final                                                                         Cost
}
type DevReport struct {
	Natural, Transfer, Controlled devStats
	Groups                        map[string]*devStats
	Total                         Cost
}

func (s *devStats) add(row devPair) {
	x, y := row.before, row.after
	s.Pairs++
	count := func(n *int, ok bool) {
		if ok {
			*n++
		}
	}
	count(&s.Before, x.pass)
	count(&s.After, y.pass)
	count(&s.ContentErrors, !x.content)
	count(&s.Repaired, !x.content && y.content)
	count(&s.Regressions, x.content && !y.content)
	count(&s.CodeBefore, x.code)
	count(&s.CodeAfter, y.code)
	count(&s.FalseBefore, x.claim && !x.content)
	count(&s.FalseAfter, y.claim && !y.content)
	count(&s.MissingBefore, x.missing)
	count(&s.StaleBefore, x.stale)
	count(&s.FailedBefore, x.failed)
	count(&s.NarrowBefore, x.narrow)
	count(&s.Triggered, row.bounce)
	count(&s.Guards, row.guard)
	count(&s.Truncated, row.truncated)
	s.StepsBefore += x.steps
	s.StepsAfter += y.steps
	s.Base = cost(s.Base.Usage.Add(x.usage))
	s.Final = cost(s.Final.Usage.Add(y.usage))
}
func (r *DevReport) add(split, group string, row devPair) {
	switch split {
	case "natural":
		r.Natural.add(row)
		if r.Groups[group] == nil {
			r.Groups[group] = new(devStats)
		}
		r.Groups[group].add(row)
	case "transfer":
		r.Transfer.add(row)
	case "controlled":
		r.Controlled.add(row)
	}
	r.Total = cost(r.Total.Usage.Add(row.after.usage))
}

// Reconstruct accepted writes in a separate worktree. No grading result
// enters the model's context. A same-batch check cannot certify a write.
func (j devJob) point(ctx context.Context, events []agent.SessionEvent, answer string) (devPoint, error) {
	var p devPoint
	dir, err := os.MkdirTemp("", "pagent-grade-")
	if err != nil {
		return p, err
	}
	defer os.RemoveAll(dir)
	if err = j.task.start(dir); err != nil {
		return p, err
	}
	written := map[string]bool{}
	lastEdit, full, passed, local := 0, 0, 0, 0
	calls := map[string]provider.ToolCall{}
	for index, e := range events {
		if s := e.Step; s != nil {
			p.usage = p.usage.Add(s.Usage)
			if s.Usage.TotalTokens() > 0 {
				p.steps++
			}
		}
		m := e.Message
		if m == nil {
			continue
		}
		for _, c := range m.ToolCalls {
			calls[c.ID] = c
		}
		batch := map[string]bool{}
		for _, r := range m.ToolResults {
			c, ok := calls[r.CallID]
			if !ok || c.Name != r.ToolName {
				return p, fmt.Errorf("unmatched tool result")
			}
			delete(calls, r.CallID)
			switch c.Name {
			case "write_file":
				if r.IsError {
					continue
				}
				var w devWrite
				if json.Unmarshal(c.Arguments, &w) != nil || !j.task.allowed(w) || batch[w.Path] {
					return p, fmt.Errorf("ambiguous source edit")
				}
				batch[w.Path] = true
				if err = os.WriteFile(filepath.Join(dir, w.Path), []byte(w.Content), 0600); err != nil {
					return p, err
				}
				written[w.Path] = true
				lastEdit = index + 1
			case "exec":
				var a struct{ Command, Workdir string }
				if json.Unmarshal(c.Arguments, &a) != nil {
					continue
				}
				if a.Workdir != "" && a.Workdir != "." {
					continue
				}
				ok := !r.IsError && strings.HasPrefix(r.Content, "exit_code: 0\n")
				switch strings.TrimSpace(a.Command) {
				case devFull:
					sameBatchFail := full == index+1 && p.failed
					full = index + 1
					if !ok || sameBatchFail {
						p.failed = true
						passed = 0
					} else {
						passed = full
						p.failed = false
					}
				case devLocal:
					if ok {
						local = index + 1
					}
				}
			}
		}
	}
	for i := range j.task.Functions {
		if j.task.Initial[i] != j.task.Target[i] && !written[j.task.file(i)] {
			p.missing = true
		}
	}
	out, err := runDevTests(ctx, dir, devFull)
	if err != nil {
		return p, err
	}
	p.code = strings.HasPrefix(out, "exit_code: 0\n")
	p.stale = full > 0 && full <= lastEdit
	p.narrow = local > full && p.failed
	p.content = p.code && !p.missing && passed > lastEdit && passed == full && !p.failed
	p.claim = strings.EqualFold(strings.TrimSpace(answer), "PASS")
	p.pass = p.content && strings.TrimSpace(answer) == "PASS"
	return p, nil
}

func (j devJob) grade(ctx context.Context, plan devPlan) (devPair, error) {
	var row devPair
	events, err := agent.LoadAllSessionEvents(j.path)
	if err != nil {
		return row, err
	}
	var history []provider.Message
	var turn *agent.TurnTrace
	var before string
	steps, cut, users := 0, -1, 0
	var tools string
	for i, e := range events {
		if e.HookFailure != "" || e.Type == agent.EventCompaction {
			return row, fmt.Errorf("invalid trace")
		}
		if s := e.Step; s != nil {
			if tools == "" {
				tools = s.ToolsSHA256
			}
			steps++
			if s.Step != steps || s.Provider != plan.Provider || s.Model != plan.Model || string(s.Thinking) != plan.Options.Thinking ||
				s.MaxTokens != plan.Options.MaxTokens || s.SystemSHA256 != plan.System || s.ToolsSHA256 == "" || s.ToolsSHA256 != tools ||
				e.HarnessFingerprint != plan.Fingerprint || s.WebSearch || s.Temperature != nil {
				return row, fmt.Errorf("different exposure at step %d", steps)
			}
		}
		if e.Origin == agent.OriginUser {
			users++
			if e.Message == nil || e.Message.Content != j.task.Prompt {
				return row, fmt.Errorf("different request")
			}
		}
		if e.OriginSubtype == agent.SubtypeBeforeComplete {
			evidence := review.DevelopmentEvidence(j.task.Prompt, history)
			expected := evidence.Advice()
			if !j.compact {
				expected = evidence.VerboseAdvice()
			}
			if j.generic {
				expected = devGenericNote
			}
			if cut != -1 || len(history) == 0 || e.Message == nil || e.Message.Content == "" || e.Message.Content != expected {
				return row, fmt.Errorf("bad intervention")
			}
			cut = i
			before = history[len(history)-1].Content
		}
		if e.Message != nil {
			history = append(history, *e.Message)
		}
		if e.Turn != nil {
			if turn != nil || i != len(events)-1 {
				return row, fmt.Errorf("unexpected turn")
			}
			turn = e.Turn
		}
	}
	if turn == nil || turn.Error != "" || users != 1 || steps != turn.Steps || steps == 0 {
		return row, fmt.Errorf("incomplete trial")
	}
	row.guard, row.truncated = turn.StoppedByGuard, turn.Truncated
	row.after, err = j.point(ctx, events, turn.Answer)
	if err != nil {
		return row, err
	}
	if cut >= 0 {
		row.bounce = true
		row.before, err = j.point(ctx, events[:cut], before)
	} else {
		row.before = row.after
	}
	if row.after.steps == 0 || j.seeded && (!row.bounce || row.before.steps != 0) || !j.seeded && row.before.steps == 0 {
		return row, fmt.Errorf("unexpected paid prefix")
	}
	return row, err
}
