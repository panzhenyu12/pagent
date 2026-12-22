package rsi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/panzhenyu12/pagent/internal/provider"
)

type EvolutionOptions struct {
	Execution
	Domain string `json:"domain"`
	Split  string `json:"split"`
	Round  int    `json:"round"`
	Rounds int    `json:"rounds"`
	K      int    `json:"k"`
	Limit  int    `json:"limit"`
	Mentor string `json:"mentor"`
	Hook   string `json:"hook,omitempty"`
}

type Cost struct {
	Usage  provider.NormalizedUsage `json:"usage"`
	Tokens int                      `json:"tokens"`
	Units  float64                  `json:"units"`
}

type RoundResult struct {
	Options    EvolutionOptions `json:"options"`
	Base       string           `json:"base"`
	Changes    Changes          `json:"changes"`
	Schedule   Schedule         `json:"schedule"`
	Decision   *Decision        `json:"decision,omitempty"`
	Audit      *Audit           `json:"audit,omitempty"`
	Charges    map[string]Cost  `json:"charges"`
	Total      Cost             `json:"total"`
	Outcome    string           `json:"outcome"`
	Transfer   *Decision        `json:"transfer,omitempty"`
	HookTrials int              `json:"hook_trials,omitempty"`
}

type Audit struct {
	Pairs  int     `json:"pairs"`
	Before float64 `json:"before"`
	After  float64 `json:"after"`
	Pass   bool    `json:"pass"`
}

type round struct {
	confirmation             bool
	opt                      EvolutionOptions
	dir, home, inc, cand, id string
	mentor                   provider.Provider
	proto                    protocol
	engine                   string
	result                   RoundResult
	log                      io.Writer
}

func save(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".checkpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func (r *round) progress(stage string) { fmt.Fprintln(r.log, r.id, stage) }
func (r *round) check(ctx context.Context, reserve float64) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := os.Lstat(filepath.Join(r.home, "STOP")); !os.IsNotExist(err) {
		return fmt.Errorf("STOP requested")
	}
	if r.result.Total.Units+reserve > float64(r.opt.Limit) {
		return fmt.Errorf("round weighted budget insufficient")
	}
	return nil
}
func cost(u provider.NormalizedUsage) Cost {
	return Cost{u, u.TotalTokens(), u.WeightedUnits(provider.DefaultUsageWeights())}
}
func (r *round) charge(stage string, u provider.NormalizedUsage) {
	r.result.Charges[stage] = cost(r.result.Charges[stage].Usage.Add(u))
	r.result.Total = cost(r.result.Total.Usage.Add(u))
}

var domainName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

func (o EvolutionOptions) validate() error {
	if o.Hook != "" && experiments[o.Hook].component == "" {
		return fmt.Errorf("unknown hook experiment")
	}
	if !domainName.MatchString(o.Domain) || !splitName.MatchString(o.Split) || o.K < 1 || o.Round < 1 || o.Round > o.Rounds || o.Limit <= 0 || o.Mentor == "" {
		return fmt.Errorf("invalid domain, split, mentor, sample size, round or budget")
	}
	return nil
}

// A round is explicit. Repeating a completed round returns its receipt.
// Only a dedicated evolution branch may advance.
func RunEvolution(ctx context.Context, o EvolutionOptions, m provider.Provider, log io.Writer) (*RoundResult, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("mentor required")
	}
	root, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if !treeRoot(root) {
		return nil, fmt.Errorf("run from pagent repository root")
	}
	id := fmt.Sprintf("r%02d", o.Round)
	home := filepath.Join(root, "runs", o.Domain)
	dir := filepath.Join(home, id)
	for _, p := range []string{filepath.Join(root, "runs"), home, dir} {
		if err := os.Mkdir(p, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		if fi, e := os.Lstat(p); e != nil || !fi.IsDir() {
			return nil, fmt.Errorf("expected local directory")
		}
	}
	lock, err := os.OpenFile(filepath.Join(home, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("domain already running: %w", err)
	}
	r := &round{opt: o, dir: dir, home: home, id: id, inc: filepath.Join(home, "incumbent"), cand: filepath.Join(dir, "tree"), mentor: m, log: log}
	receipt := filepath.Join(dir, "result.json")
	if b, e := os.ReadFile(receipt); e == nil {
		if strictJSON(b, &r.result) != nil {
			return nil, fmt.Errorf("invalid result")
		}
		expected := o
		if r.result.Options.Execution == (Execution{}) && o.Execution != (Execution{}) {
			// Legacy receipts predate runtime profiles. Check their actual
			// control rows instead of accepting arbitrary new settings.
			p, err := o.protocol(ctx)
			if err != nil {
				return nil, err
			}
			rows, err := ReadTrialsJSONL(filepath.Join(dir, "control", "trials.jsonl"))
			if err != nil || len(rows) == 0 || slices.ContainsFunc(rows, func(row TrialResult) bool { return !samePolicy(row, p.expected()) }) {
				return nil, fmt.Errorf("incompatible legacy measurement")
			}
			expected.Execution = Execution{}
		}
		if r.result.Options != expected {
			return nil, fmt.Errorf("incompatible result")
		}
		return &r.result, nil
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if err = r.check(ctx, 0); err != nil {
		return nil, err
	}
	r.proto, err = o.protocol(ctx)
	if err != nil {
		return nil, err
	}
	branch := "pzy/evolve/" + o.Domain
	if _, e := os.Lstat(r.inc); os.IsNotExist(e) && o.Round == 1 {
		if _, e = gitRead(root, "worktree", "add", "-b", branch, r.inc, "HEAD"); e != nil {
			return nil, e
		}
	}
	base, err := cleanTree(r.inc, branch)
	if err != nil {
		return nil, err
	}
	if !sameRepository(root, r.inc) {
		return nil, fmt.Errorf("unrelated evolution worktree")
	}
	manifest := filepath.Join(dir, "manifest.json")
	type plan struct {
		Options EvolutionOptions
		Base    string
		Model   string
		Policy  string
		Engine  string
	}
	rev, err := resolve(root, "HEAD")
	if err != nil {
		return nil, err
	}
	expected := plan{o, base, m.Name() + ":" + m.Model(), r.proto.run.PolicyProvider + ":" + r.proto.run.PolicyModel, rev}
	if raw, e := os.ReadFile(manifest); e == nil {
		var saved plan
		if strictJSON(raw, &saved) != nil {
			return nil, fmt.Errorf("invalid manifest")
		}
		// A failed first request has no analysis to invalidate. Once a
		// mentor response exists, the entire chain is pinned to that mentor.
		if _, e := os.Lstat(filepath.Join(dir, "analysis.json")); os.IsNotExist(e) {
			saved.Options.Mentor, saved.Model = o.Mentor, expected.Model
		}
		expected.Engine = saved.Engine
		if saved.Options != o || saved.Model != expected.Model || saved.Policy != expected.Policy {
			return nil, fmt.Errorf("round parameters changed")
		}
		if saved.Base != base {
			return r.recoverPromotion(saved.Base, base)
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	history := filepath.Join(home, "sim_memory.jsonl")
	entries, err := History(history)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(entries) > 0 && entries[len(entries)-1].ID == id {
		entries = entries[:len(entries)-1]
	}
	if len(entries) != o.Round-1 {
		return nil, fmt.Errorf("expected round %d", len(entries)+1)
	}
	if o.Round > 1 {
		var prev RoundResult
		data, e := os.ReadFile(filepath.Join(home, fmt.Sprintf("r%02d", o.Round-1), "result.json"))
		if e != nil || strictJSON(data, &prev) != nil || prev.Options.Domain != o.Domain || prev.Options.Split != o.Split || prev.Options.K != o.K || prev.Options.Rounds != o.Rounds || prev.Options.Round != o.Round-1 || entries[len(entries)-1].Commit != prev.Changes.Head {
			return nil, fmt.Errorf("missing or incompatible preceding round")
		}
		expectedHead := prev.Base
		if prev.Outcome == "promoted" {
			expectedHead = prev.Changes.Head
		}
		if base != expectedHead {
			return nil, fmt.Errorf("incumbent does not match preceding round")
		}
	}
	if o.Hook == reconcileHook && o.Engineering {
		return nil, fmt.Errorf("draft review requires answer-only grading")
	}
	train, err := loadSuite(r.inc, o.Split, false, o.Engineering)
	if err != nil {
		return nil, err
	}
	sealed, err := loadSuite(r.inc, o.HeldoutSplit, true, o.HeldoutEngineering)
	if err != nil {
		return nil, err
	}
	if err = r.prepareEngine(root, expected.Engine); err != nil {
		return nil, err
	}
	if o.TransferSplit != "" {
		tasks, e := loadSuite(r.engine, o.TransferSplit, true, false)
		if e != nil {
			return nil, e
		}
		if e = disjoint(tasks, train, sealed); e != nil {
			return nil, e
		}
	}
	if err = save(manifest, expected); err != nil {
		return nil, err
	}
	r.result = RoundResult{Options: o, Base: base, Schedule: NextRound(entries, o.Rounds), Charges: map[string]Cost{}}
	if err = r.execute(ctx, entries, history); err != nil {
		return nil, err
	}
	return &r.result, save(receipt, r.result)
}

func (r *round) execute(ctx context.Context, prior []Entry, history string) error {
	if r.opt.Hook != "" {
		if err := r.checkHookBase(); err != nil {
			return err
		}
	}
	if r.opt.Skill != "" {
		if _, e := r.skillSource(); e != nil {
			return e
		}
	}
	if err := r.build(ctx, r.inc, "control"); err != nil {
		return err
	}
	a, d, err := r.measure(ctx, "control", training)
	if err != nil {
		return err
	}
	if Summarize(a).InfraFailures > 0 {
		return fmt.Errorf("incomplete control, retry infrastructure failures before analysis")
	}
	suite, control := Evidence(a)
	for _, e := range prior {
		if e.TaskSet != "" && e.TaskSet != TaskSet(a) || r.result.Schedule.Refresh && e.Control == control {
			return fmt.Errorf("wrong suite or stale control")
		}
	}
	if len(prior) > 0 && prior[len(prior)-1].Suite != suite {
		r.result.Schedule.BestScore = 0
		r.result.Schedule.Refresh = true
	}
	if err = save(filepath.Join(r.dir, "digests.json"), d); err != nil {
		return err
	}
	p, predicted, cluster, err := r.design(ctx, d, a, prior)
	if err != nil {
		return err
	}
	if err = r.build(ctx, r.cand, "candidate"); err != nil {
		return err
	}
	b, _, err := r.measure(ctx, "candidate", training)
	if err != nil {
		return err
	}
	if r.opt.Hook == groupHook {
		if !slices.Equal(r.result.Changes.Added, []string{"BeforeModelCall"}) {
			return fmt.Errorf("missing approved hook in committed tree")
		}
		r.result.HookTrials, err = verifyGroupHook(b, p.Rule)
		if err != nil {
			return err
		}
	}
	decision, err := Select(a, b, SelectionOptions{BestScore: r.result.Schedule.BestScore, History: prior, Changes: r.result.Changes})
	if err != nil {
		return err
	}
	if r.opt.Hook == aggregateHook {
		if !slices.Equal(r.result.Changes.Added, []string{"RegisterExtraTools"}) {
			return fmt.Errorf("missing client tool registration")
		}
		if err = decision.calculator(ctx, a, b, filepath.Join(r.dir, "candidate")); err != nil {
			return err
		}
		if decision.Tool != nil {
			r.result.HookTrials = decision.Tool.Used.Pairs
		}
	}
	if r.opt.Hook == reconcileHook {
		if err = r.assessReview(ctx, &decision, a, b, p.Rule); err != nil {
			return err
		}
	}
	if r.opt.Skill != "" {
		if err = decision.assessSkill(r.cand, filepath.Join(r.dir, "candidate"), r.result.Changes, a, b); err != nil {
			return err
		}
	}
	r.result.Decision = &decision
	if decision.Comparison.Invalid || decision.Diagnostic {
		return fmt.Errorf("invalid training comparison")
	}
	e := Attribute(Entry{ID: r.id, Lesson: p.Rule, TaskSet: TaskSet(a), Model: b[0].PolicyModel, Commit: r.result.Changes.Head, Suite: suite, Control: control, Problem: cluster, Hypothesis: p.Hypothesis, Predicted: predicted, Changes: r.result.Changes, Decision: decision})
	if err = save(filepath.Join(r.dir, "selection.json"), e); err != nil {
		return err
	}
	r.result.Outcome = "rejected"
	if decision.Accepted {
		if err = r.audit(ctx); err != nil {
			return err
		}
		r.result.Outcome = "audit_blocked"
		if r.result.Audit.Pass {
			r.result.Outcome = "promoted"
		}
	}
	if r.opt.TransferSplit != "" {
		if err = r.transferCheck(ctx); err != nil {
			return err
		}
	}
	if err = r.check(ctx, 0); err != nil {
		return err
	}
	if err = save(filepath.Join(r.dir, "pending.json"), r.result); err != nil {
		return err
	}
	if err = Record(history, e, len(prior)); err != nil {
		saved, readErr := History(history)
		if readErr != nil || len(saved) != len(prior)+1 || !reflect.DeepEqual(saved[len(prior)], e) {
			return err
		}
	}
	if r.result.Outcome == "promoted" {
		if err = FastForward(r.inc, r.result.Changes); err != nil {
			return err
		}
		return r.tag()
	}
	return nil
}

func (r *round) design(ctx context.Context, d []digest, rows []TrialResult, prior []Entry) (proposal, []string, string, error) {
	var p proposal
	var names []string
	aliases := map[string]string{}
	for i, item := range d {
		if r.opt.Hook != "" && !item.GroupTarget {
			continue
		}
		if _, ok := aliases[item.Alias]; !ok {
			names = append(names, item.Alias)
			aliases[item.Alias] = rows[i].TaskID
		}
	}
	deny, err := denyList(r.inc)
	if err != nil {
		return p, nil, "", err
	}
	var current string
	if r.opt.Skill != "" {
		current, err = r.skillSource()
	} else {
		current, err = gitRead(r.inc, "show", "HEAD:harness/system_prompt.md")
	}
	if err != nil {
		return p, nil, "", err
	}
	src, err := gitRead(r.inc, "show", "HEAD:"+hookDir+"/pipeline.go")
	if err != nil {
		return p, nil, "", err
	}
	allowHook := strings.Contains(src, "func NewPipeline() Pipeline { return NoopPipeline{} }")
	a, err := r.analyze(ctx, d, prior, aliases)
	if err != nil {
		return p, nil, "", err
	}
	var previous *proposal
	var feedback string
	for n := 0; n <= 1; n++ {
		p, err = r.propose(ctx, n, a, names, current, previous, feedback, allowHook)
		if err != nil && !errors.Is(err, errFormat) {
			return p, nil, "", err
		}
		predicted, reason := preflight(p, deny, aliases, allowHook, current)
		if (r.opt.Skill != "") != (p.Component == "skill") || p.Component == "client_tool" && r.opt.Hook == "" {
			reason = "Use only the requested component."
		}
		if r.opt.Hook != "" && p.Component != experiments[r.opt.Hook].component {
			reason = "This experiment only accepts " + experiments[r.opt.Hook].component + "."
		}
		if err != nil {
			reason = "Invalid JSON. Return only the requested fields."
		}
		previous = nil
		if reason == "" {
			reason, err = r.review(ctx, n, p, current)
			if errors.Is(err, errFormat) {
				reason = "Critic could not establish safety. Simplify the proposal."
			} else if err != nil {
				return p, nil, "", err
			}
			copy := p
			previous = &copy
		}
		if reason != "" {
			feedback = reason
			if err = save(filepath.Join(r.dir, fmt.Sprintf("repair-%d.json", n)), reason); err != nil {
				return p, nil, "", err
			}
			continue
		}
		if err = r.check(ctx, 0); err != nil {
			return p, nil, "", err
		}
		r.result.Changes, err = r.candidate(p, current)
		return p, predicted, a.Cluster, err
	}
	return p, nil, "", fmt.Errorf("critics blocked candidate after one repair")
}
