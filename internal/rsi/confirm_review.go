package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

// An intervention is a continuation of a shared draft. Selection compares
// only the two on-demand policies. No extra calls on skipped drafts.
type reviewPlan struct {
	LocatedOnly                                  bool `json:"located_only,omitempty"`
	Options                                      EvolutionOptions
	Engine, Provider, Model, System, Fingerprint string
	Train, Audit                                 string
	Rules                                        []reviewRule
	Suites                                       []string
}

type contentChange struct {
	Errors      int `json:"errors"`
	Repaired    int `json:"repaired"`
	Regressions int `json:"regressions"`
	Unparsed    int `json:"unparsed"`
}

type reviewMeasurement struct {
	GuardStops     int            `json:"guard_stops,omitempty"`
	Prior          ReviewPair     `json:"prior"`
	Located        ReviewPair     `json:"located"`
	PriorContent   *contentChange `json:"prior_content,omitempty"`
	LocatedContent *contentChange `json:"located_content,omitempty"`
	Triggered      int            `json:"triggered"`
	Paid           Cost           `json:"paid"`
	Decision       *Decision      `json:"decision,omitempty"`
	Audit          *Audit         `json:"audit,omitempty"`
}

type reviewBlock struct {
	First   string            `json:"first"`
	Train   reviewMeasurement `json:"train"`
	Scoped  reviewMeasurement `json:"scoped"`
	General reviewMeasurement `json:"general"`
	Paid    Cost              `json:"paid"`
}

type ReviewConfirmation struct {
	LocatedOnly bool           `json:"located_only,omitempty"`
	Blocks      [2]reviewBlock `json:"blocks"`
	Stable      bool           `json:"stable"`
	Total       Cost           `json:"total"`
}

func (m reviewMeasurement) passedAudit() bool {
	return m.GuardStops == 0 && m.Audit != nil && m.Audit.Pass && m.Audit.Pairs > 0 && m.Audit.Pairs == m.Prior.Pairs && m.Prior.Pairs == m.Located.Pairs
}

func (c *ReviewConfirmation) finish() {
	c.Stable = !c.LocatedOnly
	c.Total = Cost{}
	for i, b := range c.Blocks {
		c.Total = cost(c.Total.Usage.Add(b.Paid.Usage))
		t, s, g := b.Train, b.Scoped, b.General
		if b.First != []string{"prior", "located"}[i] || t.GuardStops != 0 || t.Decision == nil || !t.Decision.Accepted || t.Decision.Diagnostic ||
			t.Decision.Comparison.Invalid || t.Decision.Comparison.DroppedPairs != 0 || t.Decision.Comparison.ValidPairs < 1 ||
			t.Decision.Comparison.ValidPairs != t.Prior.Pairs || t.Prior.Pairs != t.Located.Pairs || t.Triggered == 0 ||
			t.LocatedContent == nil || t.LocatedContent.Repaired <= t.LocatedContent.Regressions ||
			!s.passedAudit() || s.Triggered == 0 || s.LocatedContent == nil || s.PriorContent == nil ||
			s.LocatedContent.Repaired-s.LocatedContent.Regressions < s.PriorContent.Repaired-s.PriorContent.Regressions ||
			!g.passedAudit() {
			c.Stable = false
		}
	}
}

var numericList = regexp.MustCompile(`^[0-9]+(?:[\s,，、;；]+[0-9]+)*$`)
var numberID = regexp.MustCompile(`[0-9]+`)
var expectedNumber = regexp.MustCompile(`^\\b([0-9]+)\\b$`)

// Grade membership only after review. This code is never used to route,
// construct feedback, or pass source data to the model.
func membership(text string, spec GraderSpec) (correct, parsed bool) {
	s := strings.TrimSpace(text)
	if !numericList.MatchString(s) {
		var only string
		for line := range strings.SplitSeq(s, "\n") {
			line = strings.TrimSpace(line)
			for _, tag := range []string{"**", "`"} {
				if len(line) > 2*len(tag) && strings.HasPrefix(line, tag) && strings.HasSuffix(line, tag) {
					line = strings.TrimSpace(line[len(tag) : len(line)-len(tag)])
				}
			}
			if numericList.MatchString(line) {
				if only != "" {
					return false, false
				}
				only = line
			}
		}
		if only == "" {
			return false, false
		}
		s = only
	}
	if len(spec.AnswerRegex) < 2 {
		return false, false
	}
	expected := map[string]bool{}
	for _, pattern := range spec.AnswerRegex[1:] {
		m := expectedNumber.FindStringSubmatch(pattern)
		if m == nil {
			return false, false
		}
		expected[m[1]] = true
	}
	got := map[string]bool{}
	for _, n := range numberID.FindAllString(s, -1) {
		got[n] = true
	}
	return reflect.DeepEqual(expected, got), true
}

func (m *contentChange) add(draft, final string, spec GraderSpec) {
	a, ok := membership(draft, spec)
	if !ok {
		m.Unparsed++
		return
	}
	b, known := membership(final, spec)
	if !a {
		m.Errors++
		if b {
			m.Repaired++
		}
	} else if known && !b {
		m.Regressions++
	}
}

func checkLocatedRules(r []reviewRule) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = reviewRules(raw); err != nil {
		return err
	}
	if len(r) != 3 || r[1].OnDemand || !r[2].OnDemand || !r[2].CheckPages ||
		strings.Contains(r[1].Rule, review.OutcomeEvidence) || r[2].Rule != r[1].Rule+" "+review.OutcomeEvidence {
		return fmt.Errorf("expected the original generic, prior and located review rules")
	}
	return nil
}

// Reconstruct and recheck all stages, including skipped and previously
// completed trials, before interpreting a result. Only training is unsealed.
func ConfirmReview(ctx context.Context, o EvolutionOptions, name, rules, train, audit string, verify, locatedOnly bool, log io.Writer) (*ReviewConfirmation, error) {
	return confirmReview(ctx, o, name, rules, train, audit, verify, locatedOnly, log, nil)
}

func confirmReview(ctx context.Context, o EvolutionOptions, name, rules, train, audit string, verify, locatedOnly bool, log io.Writer, report *FinalReport) (*ReviewConfirmation, error) {
	if !domainName.MatchString(name) {
		return nil, fmt.Errorf("invalid confirmation name")
	}
	home, err := filepath.Abs(filepath.Join("runs", "confirm-review", name))
	if err != nil {
		return nil, err
	}
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return nil, err
	}
	var p protocol
	var plan reviewPlan
	if verify {
		raw, e := os.ReadFile(filepath.Join(home, "manifest.json"))
		if e != nil {
			return nil, e
		}
		if strictJSON(raw, &plan) != nil {
			return nil, fmt.Errorf("invalid review manifest")
		}
		o = plan.Options
		p = protocol{auditOnly: true, run: RunConfig{PolicyProvider: plan.Provider, PolicyModel: plan.Model, ThinkingLevel: provider.ThinkingLevel(o.Thinking), MaxSteps: o.MaxSteps, MaxRepeat: o.MaxRepeat, MaxOutputTokens: o.MaxTokens, Budget: o.TaskBudget, Concurrency: o.Concurrency}}
	} else {
		raw, e := os.ReadFile(rules)
		if e != nil {
			return nil, e
		}
		if plan.Rules, e = reviewRules(raw); e != nil {
			return nil, e
		}
		if plan.Engine, e = resolve(".", "HEAD"); e != nil {
			return nil, e
		}
		if p, e = o.policyProtocol(ctx); e != nil {
			return nil, e
		}
		env := provider.ReadEnvConfig()
		p.run.ProviderFactory = func(c context.Context) (provider.Provider, error) { return provider.NewFromSpec(c, o.Policy, env) }
		plan.Options, plan.Provider, plan.Model = o, p.run.PolicyProvider, p.run.PolicyModel
		plan.Train, plan.Audit = train, audit
		plan.LocatedOnly = locatedOnly
		plan.System, plan.Fingerprint = hashText(h.SystemPrompt), h.Fingerprint
		if e = os.MkdirAll(home, 0700); e != nil {
			return nil, e
		}
		lock, e := os.OpenFile(filepath.Join(home, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if e != nil {
			return nil, e
		}
		defer lock.Close()
		if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
			return nil, fmt.Errorf("review confirmation busy")
		}
	}
	if !validConfirmation(o) || o.K < 2 || checkLocatedRules(plan.Rules) != nil || len(plan.Engine) < 7 ||
		plan.System != hashText(h.SystemPrompt) || plan.Fingerprint != h.Fingerprint {
		return nil, fmt.Errorf("invalid or changed confirmation inputs")
	}
	if err = p.checkLimits(h); err != nil {
		return nil, err
	}
	p.run.Harness, p.run.HarnessCommit, p.run.TrialsPerTask = h, plan.Engine, 1
	var sets [][]TaskSpec
	var hashes []string
	for i, split := range []string{plan.Train, plan.Audit, o.HeldoutSplit} {
		tasks, e := loadSuite(".", split, i > 0, false)
		if e != nil {
			return nil, fmt.Errorf("incompatible review suite %d", i)
		}
		if e = disjoint(tasks, sets...); e != nil {
			return nil, e
		}
		var ids []string
		for j, t := range tasks {
			if disjoint([]TaskSpec{t}, tasks[:j]) != nil {
				return nil, fmt.Errorf("duplicate task in suite %d", i)
			}
			if i < 2 {
				if _, ok := membership("1", t.Grader); !ok || !t.ReadOnly || t.ToolFree {
					return nil, fmt.Errorf("expected numeric membership suite")
				}
			}
			ids = append(ids, t.fingerprint())
		}
		hashes = append(hashes, hashText(strings.Join(ids, "\n")))
		sets = append(sets, tasks)
	}
	if verify {
		if !slices.Equal(plan.Suites, hashes) {
			return nil, fmt.Errorf("review suite drift")
		}
	} else {
		plan.Suites = hashes
		if err = bindPlan(home, plan); err != nil {
			return nil, err
		}
	}
	c := &ReviewConfirmation{LocatedOnly: plan.LocatedOnly}
	for stage, tasks := range sets {
		for i := range c.Blocks {
			b := &c.Blocks[i]
			b.First = []string{"prior", "located"}[i]
			if plan.LocatedOnly {
				b.First = "located"
			}
			dst := []*reviewMeasurement{&b.Train, &b.Scoped, &b.General}[stage]
			id := fmt.Sprintf("b%02d-%s", i+1, []string{"train", "scope", "general"}[stage])
			var final *finalStage
			if report != nil && (stage == 0 || !report.TrainingOnly) {
				final = &finalStage{}
				report.Stages[id] = final
			}
			if err = dst.measure(ctx, p, plan, home, id, tasks, stage, i, b.Paid, log, final); err != nil {
				if stage > 0 {
					return nil, fmt.Errorf("incomplete sealed stage %s; inspect local execution status", id)
				}
				return nil, err
			}
			b.Paid = cost(b.Paid.Usage.Add(dst.Paid.Usage))
			r := round{proto: p}
			if err = r.receipt(filepath.Join(home, id+".json"), dst); err != nil {
				return nil, err
			}
		}
	}
	c.finish()
	r := round{proto: p}
	return c, r.receipt(filepath.Join(home, "result.json"), c)
}

func (m *reviewMeasurement) measure(ctx context.Context, p protocol, plan reviewPlan, home, id string, tasks []TaskSpec, stage, block int, paid Cost, log io.Writer, final *finalStage) error {
	var draft, prior, located []TrialResult
	var exposures [2]PairResult
	arm := pairArm{SystemSHA256: plan.System, Fingerprint: plan.Fingerprint}
	if stage < 2 {
		m.PriorContent = new(contentChange)
		m.LocatedContent = new(contentChange)
	}
	run := func(cfg RunConfig, label string) ([]TrialResult, error) {
		rows, err := reviewBatchForSplit(ctx, p, cfg, home, label, float64(plan.Options.Limit)-paid.Units-m.Paid.Units, log, stage > 0)
		if err != nil {
			return nil, err
		}
		for i, row := range rows {
			// A forced final answer can be graded, but disqualifies the
			// block. Keep its cost and finish the independent audits.
			if row.StoppedByGuard {
				m.GuardStops++
			}
			if row.Truncated || row.Compacted || strings.TrimSpace(row.Answer) == "" {
				return nil, fmt.Errorf("incomplete trial in %s", label)
			}
			set := 0
			if cfg.Tasks[i].ToolFree {
				set = 1
			}
			if err = exposures[set].checkExposure(row, arm, cfg.Tasks[i]); err != nil {
				return nil, err
			}
		}
		return rows, nil
	}
	for k := 0; k < plan.Options.K; k++ {
		base := fmt.Sprintf("%s-k%02d", id, k+1)
		cfg := p.run
		cfg.Tasks = tasks
		cfg.reviews = map[string]*draftReplay{}
		rows, err := run(cfg, base+"-draft")
		if err != nil {
			return err
		}
		decisions, err := decideRoutes(rows, k, false, plan.Rules[2].gate())
		if err != nil {
			return err
		}
		var idx []int
		for j, row := range rows {
			m.Paid = cost(m.Paid.Usage.Add(row.Usage))
			if len(decisions[j].Reasons) > 0 {
				idx = append(idx, j)
			}
		}
		m.Triggered += len(idx)
		sides := [2][]TrialResult{slices.Clone(rows), slices.Clone(rows)}
		for _, side := range []int{block, 1 - block} {
			// For a deterministic downstream comparison we only need
			// the shared draft and one real located continuation.
			if plan.LocatedOnly && side == 0 {
				continue
			}
			if len(idx) == 0 {
				break
			}
			cfg.Tasks = nil
			cfg.reviews = map[string]*draftReplay{}
			note := agent.ReviewPrompt(plan.Rules[side+1].Rule)
			for _, j := range idx {
				replay, e := readDraft(rows[j], note, false)
				if e != nil {
					return e
				}
				replay.onDemand, replay.conflictGate = true, plan.Rules[2].gate()
				cfg.Tasks = append(cfg.Tasks, tasks[j])
				cfg.reviews[rows[j].TaskID] = replay
			}
			checked, e := run(cfg, base+"-"+[]string{"prior", "located"}[side])
			if e != nil {
				return e
			}
			for z, j := range idx {
				y := checked[z]
				if e = checkRevision(rows[j], y, note, false); e != nil {
					return e
				}
				sides[side][j] = y
				m.Paid = cost(m.Paid.Usage.Add(lessPrefix(y.Usage, rows[j].Usage)))
			}
		}
		if paid.Units+m.Paid.Units > float64(plan.Options.Limit) {
			return fmt.Errorf("review budget exceeded")
		}
		for j, x := range rows {
			a, b := sides[0][j], sides[1][j]
			x.TrialIdx, a.TrialIdx, b.TrialIdx = k, k, k
			if final != nil {
				if err := final.add(ctx, tasks[j], x, b, plan.Options.MaxSteps, stage); err != nil {
					return err
				}
			}
			draft = append(draft, x)
			prior = append(prior, a)
			located = append(located, b)
			m.Prior.add(x, a)
			m.Located.add(x, b)
			if stage < 2 {
				m.PriorContent.add(x.Answer, a.Answer, tasks[j].Grader)
				m.LocatedContent.add(x.Answer, b.Answer, tasks[j].Grader)
			}
		}
	}
	d, err := Select(prior, located, SelectionOptions{Diagnostic: stage > 0 || plan.LocatedOnly})
	if err != nil {
		return err
	}
	if d.Comparison.Invalid || d.Comparison.ValidPairs != len(draft) {
		return fmt.Errorf("incomplete comparison")
	}
	if stage == 0 {
		m.Decision = &d
	} else {
		v := auditVerdict(d)
		m.Audit = &v
	}
	return nil
}
