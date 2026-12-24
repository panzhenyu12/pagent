package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Keep errors such as ENOENT comparable between independent fixture copies.
// Successful file reads and the requested relative paths remain unchanged.
func stableRead(def tool.ToolDef, root string, replay *draftReplay) tool.ToolDef {
	read := def.Handler
	def.Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
		out, err := read(ctx, args)
		if err != nil && strings.Contains(err.Error(), root) {
			err = fmt.Errorf("%s", strings.ReplaceAll(err.Error(), root, "."))
		}
		if err == nil && def.Name == "rg_search" && replay != nil && !replay.started {
			out = replay.searchOrder(out)
		}
		return out, err
	}
	return def
}

type reviewRule struct {
	CheckPages    bool     `json:"check_pages,omitempty"`
	CheckOutcomes bool     `json:"check_outcomes,omitempty"`
	Name          string   `json:"name"`
	Rule          string   `json:"rule"`
	OnDemand      bool     `json:"on_demand,omitempty"`
	ConflictsOnly bool     `json:"conflicts_only,omitempty"`
	CheckFilters  bool     `json:"check_filters,omitempty"`
	CheckContract bool     `json:"check_contract,omitempty"`
	Combine       []string `json:"combine,omitempty"`
}

func (r reviewRule) gate() string {
	if r.CheckPages {
		return "outcome-pages"
	}
	if r.CheckOutcomes {
		return "outcomes"
	}
	if r.CheckFilters {
		return "filtered"
	}
	if r.CheckContract {
		return "contract"
	}
	if r.ConflictsOnly {
		return "rows"
	}
	return ""
}
func reviewRules(raw []byte) ([]reviewRule, error) {
	var rules []reviewRule
	if err := strictJSON(raw, &rules); err != nil {
		return nil, err
	}
	if len(rules) < 2 || rules[0].Rule != "" {
		return nil, fmt.Errorf("first review must be generic, followed by at least one check")
	}
	seen := map[string]bool{}
	atoms := map[string]string{}
	combinations := map[string]bool{}
	routed := false
	for i, r := range rules {
		if len(r.Combine) > 0 {
			if i == 0 || len(r.Combine) < 2 || r.Rule != "" {
				return nil, fmt.Errorf("a combination must reference at least two earlier checks and supply no text")
			}
			var parts []string
			for j, id := range r.Combine {
				if atoms[id] == "" || slices.Contains(r.Combine[:j], id) {
					return nil, fmt.Errorf("invalid or repeated component %q", id)
				}
				parts = append(parts, atoms[id])
			}
			ids := slices.Clone(r.Combine)
			slices.Sort(ids)
			key := strings.Join(ids, "/")
			if combinations[key] {
				return nil, fmt.Errorf("duplicate combination %s", key)
			}
			combinations[key] = true
			r.Rule = strings.Join(parts, " ")
			rules[i] = r
		} else if i > 0 {
			atoms[r.Name] = r.Rule
		}
		if r.CheckPages && !r.CheckOutcomes {
			return nil, fmt.Errorf("page evidence requires outcome checks")
		}
		if r.CheckOutcomes && (!r.ConflictsOnly || r.CheckContract || r.CheckFilters) {
			return nil, fmt.Errorf("outcome checks require a standalone conflict rule")
		}
		if r.CheckFilters && !r.CheckContract {
			return nil, fmt.Errorf("check_filters requires check_contract")
		}
		if r.CheckContract && !r.ConflictsOnly {
			return nil, fmt.Errorf("check_contract requires conflicts_only")
		}
		if r.ConflictsOnly && !r.OnDemand {
			return nil, fmt.Errorf("conflicts_only requires on_demand")
		}
		if r.OnDemand {
			if routed || i == 0 {
				return nil, fmt.Errorf("choose a single non-generic check for on-demand comparison")
			}
			routed = true
		}
		text := strings.TrimSpace(r.Rule)
		if !splitName.MatchString(r.Name) || seen[r.Name] || text != r.Rule || (i > 0 && text == "") || len(text) > 512 || strings.ContainsAny(text, "\r\n") {
			return nil, fmt.Errorf("expected unique names and one short check per rule")
		}
		for _, prior := range rules[:i] {
			if prior.Rule == text {
				return nil, fmt.Errorf("duplicate review rule")
			}
		}
		seen[r.Name] = true
	}
	return rules, nil
}

// Only the continuation following a complete, identical draft is live. The
// session still executes the recorded read-only tools in a clean fixture.
// Replaying historical usage preserves the original guard and step limits.
type draftReplay struct {
	provider.Provider
	probe        *reviewProbe
	note         string
	messages     []provider.Message
	steps        []agent.StepTrace
	started      bool
	expected     []provider.ToolResult
	batchCalls   []provider.ToolCall
	onDemand     bool
	conflictGate string
}

// Ripgrep visits files concurrently. Recover the sampled order only if the
// fresh output contains exactly the original lines, multiplicities included.
// Complete still compares the whole message including call IDs and arguments.
func (p *draftReplay) searchOrder(out string) string {
	actual := strings.Split(out, "\n")
	slices.Sort(actual)
	for _, item := range p.expected {
		if item.ToolName != "rg_search" || item.IsError || len(item.Content) != len(out) {
			continue
		}
		want := strings.Split(item.Content, "\n")
		slices.Sort(want)
		if slices.Equal(actual, want) {
			return item.Content
		}
	}
	return out
}

func (p *draftReplay) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if p.probe != nil {
		return p.probe.complete(req)
	}
	if p.started {
		return p.Provider.Complete(ctx, req)
	}
	n, end := len(req.Messages), len(p.messages)
	if n == 0 || n > end+1 || !reflect.DeepEqual(req.Messages[:min(n, end)], p.messages[:min(n, end)]) {
		return provider.TurnResponse{}, fmt.Errorf("draft prefix diverged")
	}
	if n < end && len(p.steps) > 0 && p.messages[n].Role == provider.RoleAssistant {
		p.batchCalls = p.messages[n].ToolCalls
		p.expected = nil
		if n+1 < end {
			p.expected = p.messages[n+1].ToolResults
		}
		m, s := p.messages[n], p.steps[0]
		p.steps = p.steps[1:]
		return provider.TurnResponse{Text: m.Content, ToolCalls: m.ToolCalls, ProviderMeta: m.ProviderMeta, StopReason: provider.StopReason(s.StopReason), Usage: s.Usage}, nil
	}
	if n != end+1 || len(p.steps) != 0 || req.Messages[end].Role != provider.RoleUser || req.Messages[end].Content != p.note {
		return provider.TurnResponse{}, fmt.Errorf("missing matched review instruction")
	}
	p.started = true
	return p.Provider.Complete(ctx, req)
}

func readDraft(row TrialResult, note string, omitted bool) (*draftReplay, error) {
	events, err := agent.LoadAllSessionEvents(row.TracePath)
	if err != nil {
		return nil, err
	}
	p := &draftReplay{note: note}
	for _, e := range events {
		if e.Origin == agent.OriginHook || e.HookFailure != "" || e.Type == agent.EventCompaction {
			return nil, fmt.Errorf("unexpected intervention in draft")
		}
		if e.Message != nil {
			p.messages = append(p.messages, *e.Message)
		}
		if e.Step != nil {
			p.steps = append(p.steps, *e.Step)
		}
	}
	if len(p.steps) == 0 || len(p.messages) < 2 || p.messages[len(p.messages)-1].Role != provider.RoleAssistant {
		return nil, fmt.Errorf("incomplete draft")
	}
	if omitted {
		last := &p.messages[len(p.messages)-1]
		if omitMiddle(last.Content) != row.Answer || row.Answer == "" || len(last.ToolCalls) != 0 {
			return nil, fmt.Errorf("omission requires a single final list")
		}
		// Never replay the unmodified final response by ID or retain its reasoning.
		*last = provider.Message{Role: provider.RoleAssistant, Content: row.Answer}
	}
	p.note = review.OutcomeReview(note, p.messages[0].Content, row.Answer, p.messages)
	return p, nil
}

func omitMiddle(answer string) string {
	items := strings.Split(strings.TrimSpace(answer), ",")
	if len(items) < 2 || strings.ContainsAny(answer, "\r\n") {
		return ""
	}
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return ""
		}
	}
	i := len(items) / 2
	return strings.Join(slices.Delete(items, i, i+1), ",")
}

// Controlled omissions are a separate, unbilled prefix. Only the in-memory
// answer and grade change. The original sampled trials remain immutable.
func omissionDrafts(ctx context.Context, source string, p protocol) ([]TrialResult, error) {
	cfg := p.run
	rows, _, err := auditBatch(ctx, source, cfg.HarnessCommit, cfg.Harness.Fingerprint, cfg.Tasks, 1, true, p)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		row := &rows[i]
		g := cfg.Tasks[i].Grader
		if row.EffectiveScore() != 1 || g.Command != "" || len(g.AnswerRegex) == 0 {
			return nil, fmt.Errorf("need a fully correct answer-only batch")
		}
		row.Answer = omitMiddle(row.Answer)
		row.Grade = Grade(ctx, g, "", row.Answer)
		if row.Answer == "" || row.Grade.Passed || row.Grade.Error != "" {
			return nil, fmt.Errorf("invalid omission in %s", row.TaskID)
		}
	}
	return rows, nil
}

// Compare full message histories and step usage before the single bounce,
// including on resume. The grader is consulted only outside model requests.
func checkRevision(draft, final TrialResult, note string, omitted bool) error {
	base, err := readDraft(draft, note, omitted)
	if err != nil {
		return err
	}
	events, err := agent.LoadAllSessionEvents(final.TracePath)
	if err != nil {
		return err
	}
	seen := false
	for _, e := range events {
		if e.HookFailure != "" {
			return fmt.Errorf("failed hook")
		}
		if e.Origin == agent.OriginHook {
			if seen || len(base.messages) != 0 || len(base.steps) != 0 || e.OriginSubtype != agent.SubtypeBeforeComplete || e.Message == nil || e.Message.Role != provider.RoleUser || e.Message.Content != base.note {
				return fmt.Errorf("wrong review boundary or repeated note")
			}
			seen = true
		}
		if seen {
			continue
		}
		if e.Message != nil {
			if len(base.messages) == 0 || !reflect.DeepEqual(*e.Message, base.messages[0]) {
				return fmt.Errorf("changed prefix message")
			}
			base.messages = base.messages[1:]
		}
		if e.Step != nil {
			if len(base.steps) == 0 {
				return fmt.Errorf("unexpected prefix step")
			}
			a, b := base.steps[0], *e.Step
			a.DurationMs, b.DurationMs = 0, 0
			if !reflect.DeepEqual(a, b) {
				return fmt.Errorf("changed replay step")
			}
			base.steps = base.steps[1:]
		}
	}
	if !seen || final.Steps <= draft.Steps || final.Usage.TotalTokens() <= draft.Usage.TotalTokens() {
		return fmt.Errorf("missing review")
	}
	return nil
}

type SelfReviewResult struct {
	Scripted    bool                  `json:"scripted,omitempty"`
	Routed      *RouteResult          `json:"on_demand,omitempty"`
	Omission    bool                  `json:"omission,omitempty"`
	Draft       Cost                  `json:"draft"`
	Total       Cost                  `json:"total"` // Actual charges. Never pay twice for shared prefixes.
	Tools       string                `json:"tools"`
	FromDraft   map[string]ReviewPair `json:"from_draft"`
	FromGeneric map[string]ReviewPair `json:"from_generic"`
}

func RunSelfReview(ctx context.Context, o EvolutionOptions, ruleFile string, splits []string, output, source, probes string, allProbes bool, log io.Writer) (*SelfReviewResult, error) {
	if allProbes && probes == "" {
		return nil, fmt.Errorf("-probe-all requires -probes")
	}
	if o.K <= 0 || len(splits) == 0 || output == "" {
		return nil, fmt.Errorf("expected k, splits and output")
	}
	raw, err := os.ReadFile(ruleFile)
	if err != nil {
		return nil, err
	}
	rules, err := reviewRules(raw)
	if err != nil {
		return nil, err
	}
	tasks, groups, err := pairTasks(o, splits)
	if err != nil {
		return nil, err
	}
	p, err := o.policyProtocol(ctx)
	if err != nil {
		return nil, err
	}
	env := provider.ReadEnvConfig()
	p.run.ProviderFactory = func(c context.Context) (provider.Provider, error) { return provider.NewFromSpec(c, o.Policy, env) }
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return nil, err
	}
	if err = p.checkLimits(h); err != nil {
		return nil, err
	}
	rev, err := resolve(".", "HEAD")
	if err != nil {
		return nil, err
	}
	out, err := filepath.Abs(output)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(out, 0700); err != nil {
		return nil, err
	}
	p.run.Harness, p.run.HarnessCommit = h, rev
	p.run.Tasks, p.run.TrialsPerTask = tasks, 1
	fp := map[string]string{}
	for _, t := range tasks {
		fp[t.ID] = t.fingerprint()
	}
	plan := map[string]any{"engine": rev, "system": hashText(h.SystemPrompt), "fingerprint": h.Fingerprint,
		"tasks": fp, "splits": groups, "rules": rules, "generic": agent.ReviewPrompt(""),
		"policy": p.run.PolicyProvider + ":" + p.run.PolicyModel, "thinking": o.Thinking, "limits": p.run.limits(),
		"k": o.K, "limit": o.Limit, "concurrency": o.Concurrency}
	var seeds []TrialResult
	if probes != "" {
		if source != "" {
			return nil, fmt.Errorf("choose either scripted or omission diagnostics")
		}
		raw, err := os.ReadFile(probes)
		if err != nil {
			return nil, err
		}
		var selected []reviewRule
		for _, r := range rules {
			if r.OnDemand {
				selected = append(selected, r)
			}
		}
		if allProbes {
			selected = rules
		} else if len(selected) != 1 {
			return nil, fmt.Errorf("probes need one routed check")
		}
		dir, err := os.MkdirTemp("", "pagent-synthetic-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		seeds, err = scriptedDrafts(ctx, p.run, dir, raw)
		if err != nil {
			return nil, err
		}
		o.K, rules = 1, selected
		plan["k"], plan["rules"], plan["probes"] = 1, rules, hashText(string(raw))
	}
	if source != "" {
		src, err := filepath.Abs(source)
		if err != nil {
			return nil, err
		}
		if src == out {
			return nil, fmt.Errorf("use a separate directory for controlled omissions")
		}
		raw, err := os.ReadFile(filepath.Join(src, "trials.jsonl"))
		if err != nil {
			return nil, err
		}
		o.K = 1
		plan["k"], plan["omission_source"] = 1, hashText(string(raw))
		seeds, err = omissionDrafts(ctx, src, p)
		if err != nil {
			return nil, err
		}
	}
	if err = bindPlan(out, plan); err != nil {
		return nil, err
	}
	return reviewBatches(ctx, p, rules, o.K, o.Limit, out, seeds, probes != "", log)
}

func reviewBatch(ctx context.Context, p protocol, cfg RunConfig, out, stage string, remaining float64, log io.Writer) ([]TrialResult, error) {
	return reviewBatchForSplit(ctx, p, cfg, out, stage, remaining, log, true)
}

func reviewBatchForSplit(ctx context.Context, p protocol, cfg RunConfig, out, stage string, remaining float64, log io.Writer, diagnostic bool) ([]TrialResult, error) {
	cfg.OutDir = filepath.Join(out, stage)
	path := filepath.Join(cfg.OutDir, "trials.jsonl")
	_, existing := os.Lstat(path)
	if p.auditOnly && existing != nil {
		return nil, existing
	}
	if os.IsNotExist(existing) {
		var err error
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if _, err = os.Lstat(filepath.Join(out, "STOP")); !os.IsNotExist(err) {
			return nil, fmt.Errorf("STOP requested")
		}
		if cfg.Budget*float64(len(cfg.Tasks)) > remaining {
			return nil, fmt.Errorf("insufficient review budget")
		}
		if err = os.Mkdir(cfg.OutDir, 0700); err != nil {
			return nil, fmt.Errorf("refusing to rebill incomplete batch %s: %w", stage, err)
		}
		fmt.Fprintln(log, "measure", stage)
		rows, err := RunEval(ctx, cfg)
		if err != nil {
			return nil, err
		}
		if err = WriteTrialsJSONL(path, rows); err != nil {
			return nil, err
		}
	}
	rows, _, err := auditBatch(ctx, cfg.OutDir, cfg.HarnessCommit, cfg.Harness.Fingerprint, cfg.Tasks, 1, diagnostic, p)
	if err != nil || existing != nil || strings.HasSuffix(stage, "-prefix") {
		return rows, err
	}
	// Only resume a failed local replay before any live review request.
	// Keep the original evidence and every already billed completion intact.
	var missing []TaskSpec
	var indices []int
	for i, row := range rows {
		if row.Validity != ValidityAgentError || !strings.HasSuffix(row.Error, ": draft prefix diverged") || cfg.reviews[row.TaskID] == nil {
			continue
		}
		events, e := agent.LoadAllSessionEvents(row.TracePath)
		if e != nil {
			return nil, e
		}
		for _, e := range events {
			if e.Origin == agent.OriginHook {
				return nil, fmt.Errorf("cannot retry a live review")
			}
		}
		indices = append(indices, i)
		missing = append(missing, cfg.Tasks[i])
	}
	if len(missing) > 0 {
		cfg.Tasks = missing
		fixed, e := reviewBatchForSplit(ctx, p, cfg, out, stage+"-prefix", remaining, log, diagnostic)
		if e != nil {
			return nil, e
		}
		for j, i := range indices {
			rows[i] = fixed[j]
		}
	}
	return rows, nil
}

func lessPrefix(a, b provider.NormalizedUsage) provider.NormalizedUsage {
	return provider.NormalizedUsage{UncachedInput: a.UncachedInput - b.UncachedInput, CacheRead: a.CacheRead - b.CacheRead, CacheWrite: a.CacheWrite - b.CacheWrite, Output: a.Output - b.Output, Reasoning: a.Reasoning - b.Reasoning}
}

// Rotate check order across tasks and blocks. Each draft receives every arm.
// The order is independent of grade, prompt content and tool outcomes.
func reviewBatches(ctx context.Context, p protocol, rules []reviewRule, k, limit int, out string, seeds []TrialResult, scripted bool, log io.Writer) (*SelfReviewResult, error) {
	omitted := seeds != nil && !scripted
	result := &SelfReviewResult{Scripted: scripted, Omission: omitted, FromDraft: map[string]ReviewPair{}, FromGeneric: map[string]ReviewPair{}}
	var exposure PairResult
	h := p.run.Harness
	arm := pairArm{SystemSHA256: hashText(h.SystemPrompt), Fingerprint: h.Fingerprint}
	for block := 0; block < k; block++ {
		var decisions []RouteDecision
		var draft []TrialResult
		matched := make([][]TrialResult, len(rules))
		for i := range matched {
			matched[i] = make([]TrialResult, len(p.run.Tasks))
		}
		for pass := -1; pass < len(rules); pass++ {
			cfg := p.run
			name := fmt.Sprintf("b%02d-p%02d", block+1, pass+1)
			cfg.reviews = map[string]*draftReplay{}
			if pass >= 0 {
				for i, d := range draft {
					r := rules[(i+block+pass)%len(rules)]
					replay, err := readDraft(d, agent.ReviewPrompt(r.Rule), omitted)
					if err != nil {
						return nil, err
					}
					// Triggered continuations also exercise the live CLI gate. On
					// skipped drafts, only the fixed counterfactual needs a call.
					replay.onDemand = r.OnDemand && len(decisions[i].Reasons) > 0
					if replay.onDemand {
						replay.conflictGate = r.gate()
					}
					cfg.reviews[d.TaskID] = replay
				}
			}
			batch := seeds
			var err error
			if pass >= 0 || seeds == nil {
				batch, err = reviewBatch(ctx, p, cfg, out, name, float64(limit)-result.Total.Units, log)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
			}
			if pass < 0 {
				draft = batch
				for _, rule := range rules {
					if rule.OnDemand {
						decisions, err = decideRoutes(draft, block, omitted, rule.gate())
						if err != nil {
							return nil, err
						}
					}
				}
			}
			for i, row := range batch {
				if p.auditOnly && (row.Truncated || row.StoppedByGuard || row.Compacted || strings.TrimSpace(row.Answer) == "") {
					return nil, fmt.Errorf("incomplete validation trial")
				}
				if err = exposure.checkExposure(row, arm, cfg.Tasks[i]); err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				usage := row.Usage
				if pass < 0 {
					if row.Truncated || row.StoppedByGuard || strings.TrimSpace(row.Answer) == "" {
						return nil, fmt.Errorf("incomplete draft %s", row.TaskID)
					}
					result.Draft = cost(result.Draft.Usage.Add(usage))
					if seeds != nil {
						continue
					}
				} else {
					idx := (i + block + pass) % len(rules)
					if err = checkRevision(draft[i], row, agent.ReviewPrompt(rules[idx].Rule), omitted); err != nil {
						return nil, fmt.Errorf("%s %s: %w", name, row.TaskID, err)
					}
					usage = lessPrefix(row.Usage, draft[i].Usage)
					matched[idx][i] = row
				}
				result.Total = cost(result.Total.Usage.Add(usage))
			}
			fmt.Fprintln(log, "verified", name, "tokens", result.Total.Tokens)
		}
		for j, r := range rules {
			if r.OnDemand {
				if result.Routed == nil {
					result.Routed = &RouteResult{Rule: r.Name}
				}
				result.Routed.add(decisions, draft, matched[j])
			}
			a, b := result.FromDraft[r.Name], result.FromGeneric[r.Name]
			for i, d := range draft {
				a.add(d, matched[j][i])
				b.add(matched[0][i], matched[j][i])
			}
			result.FromDraft[r.Name] = a
			if j > 0 {
				result.FromGeneric[r.Name] = b
			}
		}
	}
	result.Tools = exposure.ToolsSHA256
	if p.auditOnly {
		return result, nil
	}
	return result, save(filepath.Join(out, "result.json"), result)
}
