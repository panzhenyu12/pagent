// Replay the fixed synthetic controls up to their first complete
// answer. Only calls after BeforeComplete reach the configured model. Historical
// steps retain their original usage so the normal guard budget is enforced.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

const ledgerDir = "runs/m3b-first/r04/probe"

type replay struct {
	provider.Provider
	messages []provider.Message
	steps    []agent.StepTrace
	started  bool
}

func (p *replay) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if !p.started {
		n := len(req.Messages)
		end := len(p.messages)
		// Run the recorded tool calls afresh in the isolated read-only fixture.
		// Refuse a changed prompt, tool result or prior assistant message.
		if n == 0 || n > end+1 || !reflect.DeepEqual(req.Messages[:min(n, end)], p.messages[:min(n, end)]) {
			return provider.TurnResponse{}, fmt.Errorf("synthetic replay diverged at message %d", n)
		}
		if n < end && p.messages[n].Role == provider.RoleAssistant && len(p.steps) > 0 {
			m, s := p.messages[n], p.steps[0]
			p.steps = p.steps[1:]
			return provider.TurnResponse{Text: m.Content, ToolCalls: m.ToolCalls, ProviderMeta: m.ProviderMeta,
				StopReason: provider.StopReason(s.StopReason), Usage: s.Usage}, nil
		}
		if n != end+1 || len(p.steps) != 0 || req.Messages[end].Role != provider.RoleUser {
			return provider.TurnResponse{}, fmt.Errorf("expected exactly one review note after draft")
		}
		p.started = true
	}
	return p.Provider.Complete(ctx, req)
}

func load(source string, t rsi.TrialResult, task rsi.TaskSpec, fp string, opt rsi.EvolutionOptions) (*replay, error) {
	if !task.ReadOnly || task.Grader.Command != "" || task.Grader.Kind != "regex" || task.ID != t.TaskID ||
		task.FixtureHash != t.FixtureHash || fp != t.HarnessFingerprint || t.Validity != rsi.ValidityOK || t.Temperature != nil {
		return nil, fmt.Errorf("unmatched baseline")
	}
	events, err := agent.LoadAllSessionEvents(filepath.Join(source, "traces", filepath.Base(t.TracePath)))
	if err != nil {
		return nil, err
	}
	p := &replay{}
	for _, e := range events {
		if e.Origin == agent.OriginHook || e.Origin == agent.OriginSynthetic || e.HarnessFingerprint != fp {
			return nil, fmt.Errorf("unexpected baseline event")
		}
		if e.Message != nil {
			p.messages = append(p.messages, *e.Message)
		}
		if s := e.Step; s != nil {
			if s.Provider != t.PolicyProvider || s.Model != t.PolicyModel || s.Thinking != opt.Thinking || s.MaxTokens != opt.MaxTokens ||
				!reflect.DeepEqual(s.Tools, []string{"rg_search", "read_file", "read_artifact"}) {
				return nil, fmt.Errorf("unexpected model or tools")
			}
			p.steps = append(p.steps, *s)
		}
	}
	if len(p.messages) < 2 || p.messages[0].Content != task.Prompt || p.messages[len(p.messages)-1].Content != t.Answer ||
		len(p.steps) != t.Steps || len(p.steps) == 0 || p.steps[len(p.steps)-1].StopReason != "end_turn" {
		return nil, fmt.Errorf("incomplete baseline")
	}
	return p, nil
}

func main() {
	config := flag.String("config", "rsi.json", "measurement profile matching the original controls")
	out := flag.String("out", "", "new directory for synthetic replay results (incurs model charges)")
	check := flag.String("audit", "", "offline review-decision check on an existing run directory")
	faults := flag.Bool("ledger-faults", false, "run the M3b synthetic fault diagnostic only (requires the round-four candidate build)")
	flag.Parse()
	if *check != "" {
		if *faults || *out != "" || flag.NArg() != 0 {
			log.Fatal("use -audit alone")
		}
		if err := audit(*check); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *out == "" || flag.NArg() != 0 {
		log.Fatal("specify -out <new directory> to run online replay")
	}
	opt, err := rsi.LoadOptions(*config)
	if err != nil {
		log.Fatal(err)
	}
	if opt.K < 1 || opt.MaxSteps < 1 || opt.MaxTokens < 1 || opt.MaxRepeat < 1 || opt.TaskBudget <= 0 || opt.Thinking == "" {
		log.Fatal("incomplete replay profile")
	}
	h, err := harness.LoadEmbedded()
	if err != nil {
		log.Fatal(err)
	}
	source, split := "runs/m1b/trace-cases", "eval/trace-cases"
	if *faults {
		source, split = ledgerDir+"/candidate", ledgerDir+"/tasks"
	}
	tasks, err := rsi.LoadTasks(split)
	if err != nil {
		log.Fatal(err)
	}
	controls, err := rsi.ReadTrialsJSONL(filepath.Join(source, "trials.jsonl"))
	if err != nil || len(controls) != len(tasks)*opt.K {
		log.Fatal("expected complete synthetic baseline")
	}
	_ = provider.LoadEnvFile(".env")
	if home, err := os.UserHomeDir(); err == nil {
		_ = provider.LoadEnvFile(filepath.Join(home, ".config", "pagent", ".env"))
	}
	env := provider.ReadEnvConfig()
	policy, err := provider.NewFromSpec(context.Background(), opt.Policy, env)
	if err != nil {
		log.Fatal(err)
	}
	limits := fmt.Sprintf("%d/%g/%d/%d", opt.MaxSteps, opt.TaskBudget, opt.MaxRepeat, opt.MaxTokens)
	for _, t := range controls {
		if policy.Name() != t.PolicyProvider || policy.Model() != t.PolicyModel || t.Limits != "" && limits != t.Limits || t.Thinking != "" && string(t.Thinking) != opt.Thinking {
			log.Fatal("replay profile differs from recorded controls")
		}
	}
	if err := os.Mkdir(*out, 0700); err != nil {
		log.Fatal(err)
	}
	var results []rsi.TrialResult
	for i, t := range controls {
		task := tasks[i/opt.K]
		if t.TrialIdx != i%opt.K {
			log.Fatal("unexpected trial order")
		}
		p, err := load(source, t, task, h.Fingerprint, opt)
		if err != nil {
			log.Fatal(err)
		}
		if *faults {
			if !t.Diagnostic || !task.Diagnostic || !t.Grade.Passed || t.HarnessCommit != "7c997ff" {
				log.Fatal("expected clean diagnostic drafts from the round-four candidate")
			}
			last := &p.messages[len(p.messages)-1]
			last.Content, err = perturb(t.Answer, t.TrialIdx)
			if err != nil {
				log.Fatal(err)
			}
			// Never replay the original reasoning or response ID alongside a modified draft.
			last.ProviderMeta = nil
			t.Answer = last.Content
			t.Grade = rsi.Grade(context.Background(), task.Grader, "", t.Answer)
			if t.Grade.Passed {
				log.Fatal("ineffective perturbation")
			}
		}
		res, err := rsi.RunEval(context.Background(), rsi.RunConfig{
			Tasks: []rsi.TaskSpec{task}, TrialsPerTask: 1, Concurrency: 1, Harness: h,
			OutDir:   filepath.Join(*out, fmt.Sprintf("t%d", t.TrialIdx)),
			MaxSteps: opt.MaxSteps, MaxOutputTokens: opt.MaxTokens, Budget: opt.TaskBudget, MaxRepeat: opt.MaxRepeat, ThinkingLevel: provider.ThinkingLevel(opt.Thinking),
			ProviderFactory: func(ctx context.Context) (provider.Provider, error) {
				live, err := provider.NewFromSpec(ctx, opt.Policy, env)
				p.Provider = live
				return p, err
			},
		})
		if err != nil {
			log.Fatal(err)
		}
		r := res[0]
		if r.Validity != rsi.ValidityOK || len(p.steps) != 0 ||
			(!p.started && (t.Answer != r.Answer || t.Usage != r.Usage)) {
			log.Fatalf("%s t%d invalid replay (%s), inspect local trace", task.ID, t.TrialIdx, r.Validity)
		}
		r.TrialIdx = t.TrialIdx
		r.Diagnostic = true
		results = append(results, r)
		fmt.Printf("%s t%d reviewed=%t pass %t -> %t\n", task.ID, t.TrialIdx, p.started, t.Grade.Passed, r.Grade.Passed)
	}
	if err := rsi.WriteTrialsJSONL(filepath.Join(*out, "trials.jsonl"), results); err != nil {
		log.Fatal(err)
	}
}
