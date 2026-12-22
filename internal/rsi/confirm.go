package rsi

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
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
		if b.Decision == nil || !b.Decision.Accepted || b.Decision.Diagnostic || b.Decision.Comparison.Invalid || b.Decision.Comparison.DroppedPairs != 0 || b.Audit == nil || !b.Audit.Pass {
			c.Stable = false
		}
	}
}

func Confirm(ctx context.Context, o EvolutionOptions, base, head, name string, log io.Writer) (*Confirmation, error) {
	if !domainName.MatchString(name) || base == "" || head == "" || o.K <= 0 || o.Hook != "" || o.Skill != "" || o.TransferSplit != "" || !splitName.MatchString(o.Split) {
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
	if !slices.Equal(changes.Components, []string{"prompt"}) {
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
	c := Confirmation{Changes: changes}
	for i, order := range [][]string{{"control", "candidate"}, {"candidate", "control"}} {
		r.dir = filepath.Join(home, fmt.Sprintf("b%02d", i+1))
		if err = os.MkdirAll(r.dir, 0700); err != nil {
			return nil, err
		}
		r.result = RoundResult{Base: changes.Base, Changes: changes, Charges: map[string]Cost{}}
		if err = r.build(ctx, r.inc, "control"); err != nil {
			return nil, err
		}
		if err = r.build(ctx, r.cand, "candidate"); err != nil {
			return nil, err
		}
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
		if err = save(filepath.Join(r.dir, "result.json"), r.result); err != nil {
			return nil, err
		}
		c.Blocks = append(c.Blocks, r.result)
		c.Total = cost(c.Total.Usage.Add(r.result.Total.Usage))
	}
	c.finish()
	return &c, save(filepath.Join(home, "result.json"), c)
}
