package rsi

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type devPlan struct {
	Options                                             EvolutionOptions
	Model, Provider, Engine, Suite, System, Fingerprint string
}
type devJob struct {
	task   devCase
	seeded bool
	path   string
}

func readDevCases() ([]devCase, string, error) {
	b, e := os.ReadFile("eval/experiments/m3-dev/cases.json")
	if e != nil {
		return nil, "", e
	}
	var cases []devCase
	if e = strictJSON(b, &cases); e != nil {
		return nil, "", e
	}
	seen := map[string]bool{}
	for _, t := range cases {
		if !domainName.MatchString(t.Name) || seen[t.Name] || seen[t.Prompt] || !agent.DevelopmentEvidence(t.Prompt, nil).Required {
			return nil, "", fmt.Errorf("invalid or duplicate developer case")
		}
		seen[t.Name], seen[t.Prompt] = true, true
	}
	if len(cases) == 0 {
		return nil, "", fmt.Errorf("empty suite")
	}
	return cases, hashText(string(b)), nil
}

func (j devJob) collect(ctx context.Context, cfg RunConfig) error {
	if _, err := os.Lstat(j.path); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		events, err := agent.LoadAllSessionEvents(j.path)
		if err != nil || len(events) == 0 || events[len(events)-1].Turn == nil || events[len(events)-1].Turn.Error != "" {
			return fmt.Errorf("incomplete developer trial, refusing to rebill")
		}
		return nil
	}
	root, err := os.MkdirTemp("", "pagent-dev-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	if err = j.task.start(root); err != nil {
		return err
	}
	reg, err := j.task.tools(root)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultTaskTimeoutSec*time.Second)
	defer cancel()
	p, err := cfg.ProviderFactory(ctx)
	if err != nil {
		return err
	}
	if j.seeded {
		p = j.task.seed(p)
	}
	store, err := agent.CreateTrialStore(j.path)
	if err != nil {
		return err
	}
	defer store.Close()
	s, err := agent.NewSession(agent.SessionConfig{
		ID: filepath.Base(j.path), Provider: p, Registry: reg, RootDir: root, Store: store, ApprovalMode: agent.ModeYOLO,
		ReviewDevelopment: true, DisableExtraTools: true, SystemPrompt: cfg.Harness.SystemPrompt,
		HarnessFingerprint: cfg.Harness.Fingerprint, GuardConfig: loopGuardFromConfig(cfg), ThinkingLevel: cfg.ThinkingLevel,
		MaxOutputTokens: cfg.MaxOutputTokens,
	})
	if err != nil {
		return err
	}
	defer s.Close()
	_, err = s.RunTurn(ctx, j.task.Prompt)
	return err
}

func devJobs(dir string, cases []devCase, k int, split string) []devJob {
	var jobs []devJob
	for i := 0; i < k; i++ {
		seeded := map[string]bool{}
		for _, t := range cases {
			if t.Heldout != (split == "transfer") || split == "controlled" && seeded[t.Group] {
				continue
			}
			seeded[t.Group] = true
			path := filepath.Join(dir, fmt.Sprintf("%s-%03d-%03d.jsonl", split, i, len(jobs)))
			jobs = append(jobs, devJob{t, split == "controlled", path})
		}
	}
	return jobs
}

func RunDevCheck(ctx context.Context, o EvolutionOptions, name string, verify bool, log io.Writer) (*DevReport, error) {
	if !domainName.MatchString(name) {
		return nil, fmt.Errorf("invalid dev run name")
	}
	cases, suite, err := readDevCases()
	if err != nil {
		return nil, err
	}
	h, err := harness.LoadDir("harness", true)
	if err != nil {
		return nil, err
	}
	home := filepath.Join("runs", "dev-check", name)
	var plan devPlan
	var p protocol
	if verify {
		b, e := os.ReadFile(filepath.Join(home, "manifest.json"))
		if e != nil {
			return nil, e
		}
		if strictJSON(b, &plan) != nil || plan.Suite != suite || plan.System != hashText(h.SystemPrompt) || plan.Fingerprint != h.Fingerprint {
			return nil, fmt.Errorf("developer inputs changed")
		}
		o = plan.Options
		p.auditOnly = true
	} else {
		if p, err = o.policyProtocol(ctx); err != nil {
			return nil, err
		}
		if err = p.checkLimits(h); err != nil {
			return nil, err
		}
		env := provider.ReadEnvConfig()
		p.run.ProviderFactory = func(c context.Context) (provider.Provider, error) { return provider.NewFromSpec(c, o.Policy, env) }
		p.run.Harness = h
		p.run.Weights = provider.DefaultUsageWeights()
		rev, e := resolve(".", "HEAD")
		if e != nil {
			return nil, e
		}
		plan = devPlan{o, p.run.PolicyModel, p.run.PolicyProvider, rev, suite, hashText(h.SystemPrompt), h.Fingerprint}
		if err = os.MkdirAll(home, 0700); err != nil {
			return nil, err
		}
		if err = bindPlan(home, plan); err != nil {
			return nil, err
		}
	}
	if !validConfirmation(o) || o.K > 100 {
		return nil, fmt.Errorf("invalid development settings")
	}
	result := &DevReport{Groups: map[string]*devStats{}}
	for _, split := range []string{"natural", "transfer", "controlled"} {
		jobs := devJobs(home, cases, o.K, split)
		for i := 0; i < len(jobs); i += o.Concurrency {
			batch := jobs[i:min(i+o.Concurrency, len(jobs))]
			if !verify {
				if _, e := os.Lstat(filepath.Join(home, "STOP")); !os.IsNotExist(e) {
					return nil, fmt.Errorf("STOP requested")
				}
				if result.Total.Units+float64(len(batch))*o.TaskBudget > float64(o.Limit) {
					return nil, fmt.Errorf("developer budget exhausted")
				}
				fmt.Fprintf(log, "measure %s %d/%d\n", split, i+len(batch), len(jobs))
			}
			errs := make([]error, len(batch))
			rows := make([]devPair, len(batch))
			var wg sync.WaitGroup
			for k, j := range batch {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if !verify {
						if errs[k] = j.collect(ctx, p.run); errs[k] != nil {
							return
						}
					}
					rows[k], errs[k] = j.grade(ctx, plan)
				}()
			}
			wg.Wait()
			for k, j := range batch {
				if errs[k] != nil {
					if split == "transfer" {
						return nil, fmt.Errorf("incomplete transfer batch")
					}
					return nil, fmt.Errorf("%s: %w", j.task.Name, errs[k])
				}
				result.add(split, j.task.Group, rows[k])
			}
		}
	}
	if result.Total.Units > float64(o.Limit) {
		return nil, fmt.Errorf("developer budget exceeded")
	}
	r := round{proto: p}
	return result, r.receipt(filepath.Join(home, "result.json"), result)
}
