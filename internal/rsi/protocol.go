package rsi

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// Execution belongs to a measurement, never to a transferable instruction.
type Execution struct {
	Policy             string  `json:"policy,omitempty"`
	Thinking           string  `json:"thinking,omitempty"`
	MaxSteps           int     `json:"max_steps,omitempty"`
	MaxRepeat          int     `json:"max_repeat,omitempty"`
	MaxTokens          int     `json:"max_tokens,omitempty"`
	TaskBudget         float64 `json:"task_budget,omitempty"`
	Concurrency        int     `json:"concurrency,omitempty"`
	HeldoutSplit       string  `json:"heldout_split,omitempty"`
	Engineering        bool    `json:"engineering,omitempty"`
	HeldoutEngineering bool    `json:"heldout_engineering,omitempty"`
	MentorThinking     string  `json:"mentor_thinking,omitempty"`
	MentorTokens       int     `json:"mentor_max_tokens,omitempty"`
	MentorTimeout      int     `json:"mentor_timeout_sec,omitempty"`
	Experience         string  `json:"experience,omitempty"`
	Features           string  `json:"features,omitempty"`
	Skill              string  `json:"skill,omitempty"`
	TransferSplit      string  `json:"transfer_split,omitempty"`
}

const maxExperienceBytes = 16384

var splitName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

func LoadOptions(path string) (EvolutionOptions, error) {
	var o EvolutionOptions
	data, err := os.ReadFile(path)
	if err != nil {
		return o, err
	}
	if err = strictJSON(data, &o); err != nil {
		return o, fmt.Errorf("invalid RSI config %s: %w", path, err)
	}
	if o.Domain != "" || o.Round != 0 {
		return o, fmt.Errorf("select domain and round on the command line")
	}
	if o.Policy == "auto" || o.Thinking == "inherit" {
		h, err := harness.LoadDir("harness", true)
		if err != nil {
			return o, err
		}
		if o.Policy == "auto" {
			o.Policy = h.Config.Provider
		}
		if o.Thinking == "inherit" {
			o.Thinking = h.Config.Thinking
		}
	}
	return o, nil
}

func (o EvolutionOptions) validateExecution() error {
	valid := func(level string) bool {
		switch provider.ThinkingLevel(level) {
		case provider.ThinkingOff, provider.ThinkingAuto, provider.ThinkingLow, provider.ThinkingMedium, provider.ThinkingHigh:
			return true
		}
		return false
	}
	if !valid(o.Thinking) || !valid(o.MentorThinking) || o.Policy == "" || min(o.MaxSteps, o.MaxRepeat, o.Concurrency, o.MaxTokens, o.MentorTokens, o.MentorTimeout) <= 0 || o.MaxTokens > harness.MaxOutputTokens || o.MentorTimeout > 86400 || o.TaskBudget <= 0 || math.IsNaN(o.TaskBudget) || o.TaskBudget > float64(o.Limit) {
		return fmt.Errorf("invalid policy, thinking, concurrency or execution limits")
	}
	if !splitName.MatchString(o.HeldoutSplit) || strings.EqualFold(o.Split, o.HeldoutSplit) {
		return fmt.Errorf("invalid or overlapping heldout split")
	}
	if o.TransferSplit != "" && (!splitName.MatchString(o.TransferSplit) || strings.EqualFold(o.TransferSplit, o.Split) || strings.EqualFold(o.TransferSplit, o.HeldoutSplit)) {
		return fmt.Errorf("expected a separate diagnostic transfer split")
	}
	if o.Skill != "" && (!splitName.MatchString(o.Skill) || o.Hook != "") {
		return fmt.Errorf("select a single skill or hook")
	}
	return nil
}

type featurePattern struct {
	name  string
	words []string
}
type protocol struct {
	auditOnly  bool // Only read completed batches. Never run, repair, or overwrite a receipt.
	run        RunConfig
	patterns   []featurePattern
	key        string
	experience string
}

func (p protocol) expected() TrialResult {
	return TrialResult{PolicyProvider: p.run.PolicyProvider, PolicyModel: p.run.PolicyModel, Thinking: p.run.ThinkingLevel, Limits: p.run.limits()}
}

func (p protocol) arguments(o EvolutionOptions) []string {
	c := p.run
	return []string{"-policy", o.Policy, "-thinking", string(c.ThinkingLevel), "-k", strconv.Itoa(o.K), "-concurrency", strconv.Itoa(c.Concurrency), "-max-steps", strconv.Itoa(c.MaxSteps), "-max-repeat", strconv.Itoa(c.MaxRepeat), "-max-tokens", strconv.Itoa(c.MaxOutputTokens), "-budget", strconv.FormatFloat(c.Budget, 'g', -1, 64), "-env-only", "-harness", "harness"}
}

func (o EvolutionOptions) policyProtocol(ctx context.Context) (protocol, error) {
	var p protocol
	if err := o.validateExecution(); err != nil {
		return p, err
	}
	env := provider.ReadEnvConfig()
	policy, err := provider.NewFromSpec(ctx, o.Policy, env)
	if err != nil {
		return p, err
	}
	p.key = env.PolicyKey(policy.Name(), policy.Model())
	p.run = RunConfig{PolicyModel: policy.Model(), PolicyProvider: policy.Name(), ThinkingLevel: provider.ThinkingLevel(o.Thinking), MaxSteps: o.MaxSteps, MaxRepeat: o.MaxRepeat, MaxOutputTokens: o.MaxTokens, Budget: o.TaskBudget, Concurrency: o.Concurrency}
	return p, nil
}

func (o EvolutionOptions) protocol(ctx context.Context) (protocol, error) {
	p, err := o.policyProtocol(ctx)
	if err != nil {
		return p, err
	}
	if o.Features != "" {
		data, err := os.ReadFile(o.Features)
		if err != nil {
			return p, err
		}
		var buckets map[string][]string
		if err = strictJSON(data, &buckets); err != nil {
			return p, err
		}
		for name, words := range buckets {
			if !splitName.MatchString(name) || len(words) == 0 || missing(words...) {
				return p, fmt.Errorf("invalid feature bucket")
			}
			p.patterns = append(p.patterns, featurePattern{name, words})
		}
		slices.SortFunc(p.patterns, func(a, b featurePattern) int { return strings.Compare(a.name, b.name) })
	}
	if o.Experience != "" {
		b, err := os.ReadFile(o.Experience)
		if err != nil {
			return p, err
		}
		if len(b) > maxExperienceBytes || strings.Contains(string(b), "PRIVATE KEY") || strings.Contains(string(b), "API_KEY=") {
			return p, fmt.Errorf("expected short, sanitized experience notes")
		}
		p.experience = string(b)
	}
	return p, nil
}

func needsWorkspace(g GraderSpec) bool {
	return g.Command != "" || len(g.FilesExist)+len(g.FileContains)+len(g.StdoutContains) > 0
}

// For deleted temporary workspaces only the signed-off list of named checks
// survives. Never run commands or file checks in the controller's directory.
func checkGrade(ctx context.Context, g GraderSpec, r TrialResult) bool {
	if r.Grade.Error != "" || r.Grade.Score != 0 && r.Grade.Score != 1 || r.Grade.Passed != (r.Grade.Score == 1) {
		return false
	}
	if !needsWorkspace(g) {
		v := Grade(ctx, g, "", r.Answer)
		return v.Error == "" && v.Score == r.Grade.Score
	}
	var names []string
	if g.Command != "" {
		names = append(names, "command_exit")
	}
	for i := range g.StdoutContains {
		names = append(names, fmt.Sprintf("stdout_contains[%d]", i))
	}
	for _, k := range g.FilesExist {
		names = append(names, "file_exists:"+k)
	}
	var files []string
	for k := range g.FileContains {
		files = append(files, "file_contains:"+k)
	}
	sort.Strings(files)
	names = append(names, files...)
	text := Grade(ctx, GraderSpec{AnswerRegex: g.AnswerRegex, AnswerNotRegex: g.AnswerNotRegex}, "", r.Answer)
	if len(r.Grade.Checks) != len(names)+len(text.Checks) {
		return false
	}
	passed := true
	for i, c := range r.Grade.Checks {
		if i < len(names) {
			if c.Name != names[i] {
				return false
			}
		} else if x := text.Checks[i-len(names)]; c.Name != x.Name || c.Passed != x.Passed {
			return false
		}
		passed = passed && c.Passed
	}
	return passed == r.Grade.Passed
}

func loadSuite(dir, split string, diagnostic, engineering bool) ([]TaskSpec, error) {
	if !splitName.MatchString(split) {
		return nil, fmt.Errorf("invalid suite directory")
	}
	path := filepath.Join(dir, "eval", split)
	for _, p := range []string{filepath.Dir(path), path} {
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("missing or unsafe suite directory %s", p)
		}
	}
	tasks, err := LoadTasks(path)
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("empty suite")
	}
	for _, t := range tasks {
		g := t.Grader
		if t.Diagnostic != diagnostic || !g.HasChecks() || len(g.StdoutContains) > 0 && g.Command == "" || (!engineering && ((!t.ReadOnly && !t.ToolFree) || needsWorkspace(g))) {
			return nil, fmt.Errorf("incompatible grading or permissions for %s (engineering=%t)", split, engineering)
		}
		if fi, e := os.Lstat(t.SourcePath); e != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("expected regular task file")
		}
		for _, patterns := range [][]string{g.AnswerRegex, g.AnswerNotRegex} {
			for _, re := range patterns {
				if _, err = regexp.Compile(re); err != nil {
					return nil, err
				}
			}
		}
	}
	_, err = VerifyFixtures(tasks, "", true)
	return tasks, err
}

// Reject silent clamping before paying for a measurement whose recorded
// limits would differ from those actually enforced by the harness.
func (p protocol) checkLimits(h *harness.Harness) error {
	c := p.run
	limited := *h
	limited.Config = h.Config.Limited()
	c.Harness = &limited
	guard := loopGuardFromConfig(c)
	if guard.MaxSteps != c.MaxSteps || guard.MaxRepeatCalls != c.MaxRepeat || guard.MaxWeightedBudget != c.Budget || limited.Config.EvalOutputTokens(c.MaxOutputTokens) != c.MaxOutputTokens {
		return fmt.Errorf("requested trial limits exceed harness caps (steps %d, budget %g, repeats %d, output %d)", guard.MaxSteps, guard.MaxWeightedBudget, guard.MaxRepeatCalls, limited.Config.EvalOutputTokens(c.MaxOutputTokens))
	}
	return nil
}

// ResolveModels records the actual models for protocol-only specs so changing
// the environment cannot silently reuse a receipt from a different model.
func (o *EvolutionOptions) ResolveModels(env provider.EnvConfig) {
	resolve := func(spec string) string {
		kind, model, _ := strings.Cut(strings.TrimSpace(spec), ":")
		kind = strings.ToLower(strings.TrimSpace(kind))
		if strings.TrimSpace(model) == "" {
			model = env.DefaultModel(kind)
		}
		return kind + ":" + strings.TrimSpace(model)
	}
	o.Policy = resolve(o.Policy)
	if o.Mentor == "policy" {
		o.Mentor = o.Policy
	} else {
		o.Mentor = resolve(o.Mentor)
	}
}

// CheckStreamLimits checks the provider and the same caps used in paired trials.
func (o EvolutionOptions) CheckStreamLimits(ctx context.Context) error {
	p, err := o.policyProtocol(ctx)
	if err != nil {
		return err
	}
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return err
	}
	if o.Mentor == "" || o.MaxSteps < 2 {
		return fmt.Errorf("stream requires mentor and two calls per task")
	}
	return p.checkLimits(h)
}
