package rsi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Confirmation repeats a frozen prompt pair in both orders. It never moves a
// branch or gives the analyst feedback from the sealed audit.
type Confirmation struct {
	Changes Changes       `json:"changes"`
	Blocks  []RoundResult `json:"blocks"`
	Total   Cost          `json:"total"`
	Stable  bool          `json:"stable"`
}

func (c *Confirmation) finish() {
	c.Stable = len(c.Blocks) == 2
	for _, b := range c.Blocks {
		d := b.Decision
		if b.Outcome != "passed" || b.Audit == nil || b.Audit.Pairs <= 0 || !b.Audit.Pass ||
			d == nil || !d.Accepted || d.Diagnostic || d.Comparison.Invalid ||
			d.Comparison.DroppedPairs != 0 || d.Comparison.ValidPairs <= 0 {
			c.Stable = false
		}
	}
}

func validConfirmation(o EvolutionOptions) bool {
	return o.K > 0 && o.Hook == "" && o.Skill == "" && o.TransferSplit == "" &&
		splitName.MatchString(o.Split) && o.validateExecution() == nil
}

func Confirm(ctx context.Context, o EvolutionOptions, base, head, name string, log io.Writer) (*Confirmation, error) {
	if !domainName.MatchString(name) || base == "" || head == "" || !validConfirmation(o) {
		return nil, fmt.Errorf("expected -base, -head, -name and plain prompt evaluation settings")
	}
	root, err := os.Getwd()
	if err != nil || !treeRoot(root) {
		return nil, fmt.Errorf("run in the repository root")
	}
	changes, err := InspectCandidate(root, base, head)
	if err != nil {
		return nil, err
	}
	paths, err := gitRead(root, "diff", "--name-only", changes.Base, changes.Head)
	if err != nil || paths != "harness/system_prompt.md\n" || !slices.Equal(changes.Components, []string{"prompt"}) {
		return nil, fmt.Errorf("confirmation requires a prompt-only candidate")
	}
	engine, err := resolve(root, "HEAD")
	if err != nil {
		return nil, err
	}
	p, err := o.policyProtocol(ctx)
	if err != nil {
		return nil, err
	}
	home := filepath.Join(root, "runs", "confirm", name)
	if err = os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(home, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("confirmation already running")
	}
	plan := map[string]any{"options": o, "changes": changes, "engine": engine, "provider": p.run.PolicyProvider, "model": p.run.PolicyModel}
	if err = bindPlan(home, plan); err != nil {
		return nil, err
	}
	r := round{opt: o, dir: home, home: home, inc: filepath.Join(home, "base"), cand: filepath.Join(home, "tree"), proto: p, log: log, confirmation: true}
	if err = r.prepareEngine(root, engine); err != nil {
		return nil, err
	}
	for _, a := range []struct{ dir, rev string }{{r.inc, changes.Base}, {r.cand, changes.Head}} {
		if _, err = os.Lstat(a.dir); os.IsNotExist(err) {
			if err = CreateCandidate(root, a.dir, a.rev); err != nil {
				return nil, err
			}
		}
		if rev, e := cleanTree(a.dir, "HEAD"); e != nil || rev != a.rev || !sameRepository(root, a.dir) {
			return nil, fmt.Errorf("unexpected confirmation tree")
		}
	}
	if issues, e := Lint(r.cand, changes.Base); e != nil || len(issues) > 0 {
		return nil, fmt.Errorf("gate: %v %v", issues, e)
	}
	train, err := loadSuite(r.inc, o.Split, false, o.Engineering)
	if err != nil {
		return nil, err
	}
	sealed, err := loadSuite(r.inc, o.HeldoutSplit, true, o.HeldoutEngineering)
	if err != nil {
		return nil, err
	}
	if err = disjoint(train, sealed); err != nil {
		return nil, err
	}
	return r.confirmBlocks(ctx, changes)
}

// Verification does not load credentials, initialize a provider, build code,
// replace receipts or fill missing trials.
func VerifyConfirmation(ctx context.Context, name string) (*Confirmation, error) {
	if !domainName.MatchString(name) {
		return nil, fmt.Errorf("invalid confirmation name")
	}
	home, err := filepath.Abs(filepath.Join("runs", "confirm", name))
	if err != nil {
		return nil, err
	}
	var plan struct {
		Options                 EvolutionOptions
		Changes                 Changes
		Engine, Provider, Model string
	}
	raw, err := os.ReadFile(filepath.Join(home, "manifest.json"))
	if err != nil {
		return nil, err
	}
	if strictJSON(raw, &plan) != nil || !validConfirmation(plan.Options) {
		return nil, fmt.Errorf("invalid manifest")
	}
	changes, err := InspectCandidate(".", plan.Changes.Base, plan.Changes.Head)
	if err != nil || !reflect.DeepEqual(changes, plan.Changes) || !slices.Equal(changes.Components, []string{"prompt"}) {
		return nil, fmt.Errorf("unexpected confirmation changes")
	}
	paths, err := gitRead(".", "diff", "--name-only", changes.Base, changes.Head)
	if err != nil || paths != "harness/system_prompt.md\n" {
		return nil, fmt.Errorf("unexpected confirmation paths")
	}
	o := plan.Options
	cfg := RunConfig{PolicyProvider: plan.Provider, PolicyModel: plan.Model, ThinkingLevel: provider.ThinkingLevel(o.Thinking), Concurrency: o.Concurrency, MaxSteps: o.MaxSteps, MaxRepeat: o.MaxRepeat, Budget: o.TaskBudget, MaxOutputTokens: o.MaxTokens}
	r := round{home: home, inc: filepath.Join(home, "base"), cand: filepath.Join(home, "tree"), engine: filepath.Join(home, "engine"), opt: o, proto: protocol{run: cfg, auditOnly: true}, log: io.Discard, confirmation: true}
	if rev, err := cleanTree(r.engine, "HEAD"); err != nil || rev != plan.Engine {
		return nil, fmt.Errorf("unexpected engine")
	}
	return r.confirmBlocks(ctx, changes)
}

func (r *round) receipt(path string, value any) error {
	if !r.proto.auditOnly {
		return save(path, value)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	expected, err := json.MarshalIndent(value, "", "  ")
	if err != nil || !bytes.Equal(bytes.TrimSpace(raw), expected) {
		return fmt.Errorf("receipt mismatch: %s", path)
	}
	return nil
}

func (r *round) confirmBlocks(ctx context.Context, changes Changes) (*Confirmation, error) {
	var err error
	home, o := r.home, r.opt
	c := Confirmation{Changes: changes}
	for i, order := range [][]string{{"control", "candidate"}, {"candidate", "control"}} {
		r.dir = filepath.Join(home, fmt.Sprintf("b%02d", i+1))
		if !r.proto.auditOnly {
			if err = os.MkdirAll(r.dir, 0700); err != nil {
				return nil, err
			}

			if err = r.build(ctx, r.inc, "control"); err != nil {
				return nil, err
			}
			if err = r.build(ctx, r.cand, "candidate"); err != nil {
				return nil, err
			}
		}
		r.result = RoundResult{Base: changes.Base, Changes: changes, Charges: map[string]Cost{}}
		rows := map[string][]TrialResult{}
		for _, side := range order {
			if rows[side], _, err = r.measure(ctx, side, training); err != nil {
				return nil, err
			}
		}
		d, e := Select(rows["control"], rows["candidate"], SelectionOptions{Changes: changes})
		if e != nil {
			return nil, e
		}
		if d.Comparison.Invalid || d.Comparison.DroppedPairs != 0 {
			return nil, fmt.Errorf("incomplete training pair")
		}
		r.result.Decision = &d
		r.result.Outcome = "rejected"
		if d.Accepted {
			if err = r.audit(ctx); err != nil {
				return nil, err
			}
			r.result.Outcome = "audit_blocked"
			if r.result.Audit.Pass {
				r.result.Outcome = "passed"
			}
		}
		r.result.Options = o
		if err = r.receipt(filepath.Join(r.dir, "result.json"), r.result); err != nil {
			return nil, err
		}
		c.Blocks = append(c.Blocks, r.result)
		c.Total = cost(c.Total.Usage.Add(r.result.Total.Usage))
	}
	c.finish()
	return &c, r.receipt(filepath.Join(home, "result.json"), c)
}
