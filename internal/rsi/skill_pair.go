package rsi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// SkillPair is a diagnostic of two frozen texts, separate from promotion.
// Every task gets one copy at the same position, including on the first request.
// Neither arm exposes a discretionary read_skill or any other skill catalog.
type SkillPair struct {
	Control, Candidate, Prompt, Out string
	Splits                          []string
}

type pairArm struct {
	Name, FileSHA256, SystemSHA256, Fingerprint string
	h                                           *harness.Harness
}

func hashText(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

func (p SkillPair) arms(h *harness.Harness) ([2]pairArm, error) {
	var arms [2]pairArm
	var header, original string
	for i, path := range []string{p.Control, p.Candidate} {
		parent := filepath.Dir(path)
		name := filepath.Base(parent)
		if !splitName.MatchString(name) || filepath.Base(path) != "SKILL.md" {
			return arms, fmt.Errorf("expected <skill>/SKILL.md")
		}
		if err := checkCatalog(filepath.Dir(parent), ".", name); err != nil {
			return arms, err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return arms, err
		}
		meta, body, err := skillParts(string(raw))
		if err != nil {
			return arms, err
		}
		if i == 1 && (meta != header || original == body || arms[0].Name != name) {
			return arms, fmt.Errorf("expected identical skill metadata and different bodies")
		}
		header, original = meta, body
		variant := h.WithSystemPrompt(h.SystemPrompt + "\n\n# Skill: " + name + "\n\n" + meta + body)
		arms[i] = pairArm{name, hashText(string(raw)), hashText(variant.SystemPrompt), variant.Fingerprint, variant}
	}
	return arms, nil
}

func pairTasks(o EvolutionOptions, splits []string) ([]TaskSpec, map[string][]string, error) {
	train, err := loadSuite(".", o.Split, false, o.Engineering)
	if err != nil {
		return nil, nil, err
	}
	audit, err := loadSuite(".", o.HeldoutSplit, true, o.HeldoutEngineering)
	if err != nil {
		return nil, nil, err
	}
	var tasks []TaskSpec
	groups := map[string][]string{}
	for _, split := range splits {
		probes, err := loadSuite(".", split, true, false)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range probes {
			if !t.ReadOnly || t.ToolFree || t.FixtureHash == "" {
				return nil, nil, fmt.Errorf("need frozen read-only probes")
			}
			if err = disjoint([]TaskSpec{t}, train, audit, tasks); err != nil {
				return nil, nil, err
			}
			groups[split] = append(groups[split], t.ID)
			tasks = append(tasks, t)
		}
	}
	slices.SortFunc(tasks, func(a, b TaskSpec) int { return strings.Compare(a.ID, b.ID) })
	return tasks, groups, nil
}

type PairResult struct {
	Decision    Decision
	Total       Cost
	ToolsSHA256 string
}

func (r *PairResult) checkExposure(row TrialResult, arm pairArm, task TaskSpec) error {
	events, err := agent.LoadAllSessionEvents(row.TracePath)
	if err != nil {
		return err
	}
	steps, prompts := 0, 0
	for _, e := range events {
		if e.Turn != nil && (e.Turn.StoppedByGuard != row.StoppedByGuard || e.Turn.Truncated != row.Truncated || e.Turn.Compacted != row.Compacted) {
			return fmt.Errorf("turn status mismatch in %s", row.TaskID)
		}
		if e.Origin == agent.OriginUser && e.Message != nil {
			if e.Message.Content != task.Prompt {
				return fmt.Errorf("different task prompt")
			}
			prompts++
		}
		if s := e.Step; s != nil {
			steps++
			if r.ToolsSHA256 == "" {
				r.ToolsSHA256 = s.ToolsSHA256
			}
			expected := []string{"rg_search", "read_file", "read_artifact"}
			if task.ToolFree {
				expected = nil
			}
			if e.HarnessFingerprint != arm.Fingerprint || s.SystemSHA256 != arm.SystemSHA256 ||
				s.ToolsSHA256 == "" || s.ToolsSHA256 != r.ToolsSHA256 || s.WebSearch ||
				!slices.Equal(s.Tools, expected) {
				return fmt.Errorf("system or tools drifted in %s", row.TaskID)
			}
		}
	}
	if steps == 0 || prompts != 1 || steps != row.Steps || row.Validity != ValidityOK {
		return fmt.Errorf("incomplete exposure in %s (%s)", row.TaskID, row.Validity)
	}
	return nil
}

// Each repetition contains both orders. Keep completed batches on disk and
// never automatically rebill an interrupted or mismatched batch.
func (p SkillPair) Run(ctx context.Context, o EvolutionOptions, log io.Writer) (*PairResult, error) {
	if p.Out == "" || len(p.Splits) == 0 || o.K < 1 || o.K > int(^uint(0)>>1)/2 {
		return nil, fmt.Errorf("expected output directory, diagnostic splits and positive k")
	}
	proto, err := o.policyProtocol(ctx)
	if err != nil {
		return nil, err
	}
	env := provider.ReadEnvConfig()
	proto.run.ProviderFactory = func(ctx context.Context) (provider.Provider, error) {
		return provider.NewFromSpec(ctx, o.Policy, env)
	}
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return nil, err
	}
	if p.Prompt != "" {
		base, err := os.ReadFile(p.Prompt)
		if err != nil {
			return nil, err
		}
		h = h.WithSystemPrompt(string(base))
		if h.SystemPrompt == "" {
			return nil, fmt.Errorf("empty base prompt")
		}
	}
	if err = proto.checkLimits(h); err != nil {
		return nil, err
	}
	arms, err := p.arms(h)
	if err != nil {
		return nil, err
	}
	tasks, groups, err := pairTasks(o, p.Splits)
	if err != nil {
		return nil, err
	}
	rev, err := resolve(".", "HEAD")
	if err != nil {
		return nil, err
	}
	out, err := filepath.Abs(p.Out)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(out, 0700); err != nil {
		return nil, err
	}
	fp := map[string]string{}
	for _, t := range tasks {
		fp[t.ID] = t.fingerprint()
	}
	plan := map[string]any{"engine": rev, "base_prompt": hashText(h.SystemPrompt), "arms": arms, "splits": groups, "tasks": fp,
		"policy": proto.run.PolicyProvider + ":" + proto.run.PolicyModel, "thinking": o.Thinking, "limits": proto.run.limits(),
		"limit": o.Limit, "concurrency": o.Concurrency, "k_per_order": o.K}
	if err := bindPlan(out, plan); err != nil {
		return nil, err
	}
	return runPairBatches(ctx, proto, arms, tasks, o.K, o.Limit, rev, out, log)
}

func bindPlan(out string, plan any) error {
	file := filepath.Join(out, "manifest.json")
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		saved, e := os.ReadFile(file)
		if e != nil || !bytes.Equal(bytes.TrimSpace(saved), data) {
			return fmt.Errorf("changed pair manifest")
		}
	} else if err != nil {
		return err
	} else {
		_, err = f.Write(append(data, '\n'))
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func runPairBatches(ctx context.Context, proto protocol, arms [2]pairArm, tasks []TaskSpec, k, limit int, rev, out string, log io.Writer) (*PairResult, error) {
	var result PairResult
	var rows [2][]TrialResult
	for block := 0; block < 2*k; block++ {
		for _, side := range []int{block % 2, 1 - block%2} {
			cfg := proto.run
			cfg.Harness, cfg.HarnessCommit = arms[side].h, rev
			cfg.TrialsPerTask, cfg.Tasks = 1, tasks
			name := fmt.Sprintf("b%02d-%s", block+1, []string{"control", "candidate"}[side])
			cfg.OutDir = filepath.Join(out, name)
			path := filepath.Join(cfg.OutDir, "trials.jsonl")
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				if err = ctx.Err(); err != nil {
					return nil, err
				}
				if _, err = os.Lstat(filepath.Join(out, "STOP")); !os.IsNotExist(err) {
					return nil, fmt.Errorf("STOP requested")
				}
				if result.Total.Units+cfg.Budget*float64(len(tasks)) > float64(limit) {
					return nil, fmt.Errorf("insufficient pair budget")
				}
				if err = os.Mkdir(cfg.OutDir, 0700); err != nil {
					return nil, fmt.Errorf("refusing to rebill incomplete batch %s: %w", name, err)
				}
				fmt.Fprintln(log, "measure", name)
				trials, err := RunEval(ctx, cfg)
				if err != nil {
					return nil, err
				}
				if err = WriteTrialsJSONL(path, trials); err != nil {
					return nil, err
				}
			}
			batch, _, err := auditBatch(ctx, cfg.OutDir, rev, cfg.Harness.Fingerprint, tasks, 1, true, proto)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			for i, t := range batch {
				if err = result.checkExposure(t, arms[side], tasks[i]); err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				result.Total = cost(result.Total.Usage.Add(t.Usage))
				t.TrialIdx = block
				rows[side] = append(rows[side], t)
			}
			fmt.Fprintln(log, "verified", name, "cumulative tokens", result.Total.Tokens)
		}
	}
	d, err := Select(rows[0], rows[1], SelectionOptions{Diagnostic: true})
	if err != nil {
		return nil, err
	}
	if !d.Diagnostic || d.Accepted || d.Comparison.Invalid || d.Comparison.DroppedPairs != 0 || d.TokensBefore+d.TokensAfter != result.Total.Tokens {
		return nil, fmt.Errorf("invalid pair comparison")
	}
	result.Decision = d
	return &result, save(filepath.Join(out, "result.json"), result)
}
