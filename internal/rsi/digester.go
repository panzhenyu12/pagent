package rsi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
)

// No free-form strings from a prompt, tool, model output, grader or trace
// cross this boundary. Only fixed feature names and measurements are sent.
type digest struct {
	agent.RetryStats
	GenerationLimits  int      `json:"generation_limits,omitempty"`
	UnreadRange       bool     `json:"unread_range,omitempty"`
	Alias             string   `json:"alias"`
	Features          []string `json:"features"`
	GroupTarget       bool     `json:"group_target,omitempty"`
	Passed            bool     `json:"passed"`
	Steps             int      `json:"steps"`
	Reads             int      `json:"reads"`
	Searches          int      `json:"searches"`
	Truncations       int      `json:"truncations"`
	AnswerTruncated   bool     `json:"answer_truncated,omitempty"`
	StoppedByGuard    bool     `json:"stopped_by_guard,omitempty"`
	Writes            int      `json:"writes,omitempty"`
	Commands          int      `json:"commands,omitempty"`
	Nonzero           int      `json:"nonzero_exits,omitempty"`
	ArtifactFollowups int      `json:"artifact_followups,omitempty"`
	RecoverySteps     int      `json:"recovery_steps,omitempty"`
	ToolErrors        int      `json:"tool_errors"`
	MultiLine         bool     `json:"multiline"`
	Input             int      `json:"input"`
	Output            int      `json:"output"`
	Units             int      `json:"units"`
}

func (p *protocol) features(prompt string) []string {
	var out []string
	prompt = strings.ToLower(prompt)
	for _, f := range p.patterns {
		for _, word := range f.words {
			if strings.Contains(prompt, strings.ToLower(word)) {
				out = append(out, f.name)
				break
			}
		}
	}
	return out
}

// Check a batch against its immutable suite, commit, policy and trace before
// trusting a previously completed stage. Never follow a trial's arbitrary path.
func auditBatch(ctx context.Context, dir, commit, fp string, tasks []TaskSpec, k int, diagnostic bool, proto protocol) ([]TrialResult, []digest, error) {
	rows, err := ReadTrialsJSONL(filepath.Join(dir, "trials.jsonl"))
	if err != nil {
		return nil, nil, err
	}
	if len(rows) != len(tasks)*k {
		return nil, nil, fmt.Errorf("incomplete trial set")
	}
	slices.SortFunc(rows, trialOrder)
	out := make([]digest, len(rows))
	var wg sync.WaitGroup
	errs := make([]error, len(rows))
	for i, r := range rows {
		t := tasks[i/k]
		expected := filepath.Join(dir, "traces", fmt.Sprintf("%s_t%d.jsonl", sanitizeTrialSlug(t.ID), i%k))
		if r.TaskID != t.ID || r.TrialIdx != i%k || r.TaskFingerprint != t.fingerprint() || r.FixtureHash != t.FixtureHash ||
			t.Critical != r.Critical || t.ToolFree != r.ToolFree || r.Diagnostic != diagnostic ||
			r.TracePath != expected || len(r.HarnessCommit) < 7 || !strings.HasPrefix(commit, r.HarnessCommit) || r.HarnessFingerprint != fp ||
			!samePolicy(r, proto.expected()) || validateTrial(r) != nil {
			return nil, nil, fmt.Errorf("mismatched trial or protocol at row %d", i)
		}
	}
	for i, r := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := tasks[i/k]
			d := digest{
				Alias: fmt.Sprintf("T%02d", 1+i/k), Features: proto.features(t.Prompt),
				Passed: r.EffectiveScore() == 1, Steps: r.Steps,
				AnswerTruncated: r.Truncated, StoppedByGuard: r.StoppedByGuard,
				MultiLine: strings.ContainsAny(strings.TrimSpace(r.Answer), "\r\n"),
				Input:     r.Usage.TotalInput(), Output: r.Usage.Output, Units: int(r.WeightedUnits),
			}
			fi, err := os.Lstat(r.TracePath)
			if err != nil || !fi.Mode().IsRegular() {
				errs[i] = fmt.Errorf("missing or nonregular trace %d", i)
				return
			}
			events, err := agent.LoadAllSessionEvents(r.TracePath)
			if err != nil {
				errs[i] = err
				return
			}
			var total provider.NormalizedUsage
			var messages []provider.Message
			turns, steps, failure := 0, 0, 0
			truncated := false
			for _, ev := range events {
				if ev.Step != nil {
					steps++
					if ev.Step.StopReason == string(provider.StopMaxTokens) {
						d.GenerationLimits++
					}
					total = total.Add(ev.Step.Usage)
					if ev.Step.Model != r.PolicyModel || ev.Step.Provider != r.PolicyProvider || ev.Step.Thinking != string(r.Thinking) || ev.Step.MaxTokens != proto.run.MaxOutputTokens || ev.Step.Temperature != nil {
						errs[i] = fmt.Errorf("trace policy mismatch %d", i)
						return
					}
				}
				if ev.Turn != nil {
					turns++
					if r.Validity == ValidityOK && ev.Turn.Answer != r.Answer {
						errs[i] = fmt.Errorf("trace answer mismatch %d", i)
						return
					}
				}
				if ev.Message == nil {
					continue
				}
				messages = append(messages, *ev.Message)
				for _, res := range ev.Message.ToolResults {
					failed := res.IsError
					switch res.ToolName {
					case "write_file":
						d.Writes++
					case "exec":
						d.Commands++
						if strings.HasPrefix(res.Content, "exit_code: ") && !strings.HasPrefix(res.Content, "exit_code: 0\n") {
							d.Nonzero++
							failed = true
						}
					case "rg_search":
						d.Searches++
					case "read_file", "read_artifact":
						d.Reads++
						if res.ToolName == "read_artifact" && truncated {
							d.ArtifactFollowups++
							truncated = false
						}
					}
					if failed && failure == 0 {
						failure = steps
					}
					if res.IsError {
						d.ToolErrors++
					}
					if strings.Contains(res.Content, "[output truncated:") || strings.Contains(res.Content, "[rg_search truncated") {
						d.Truncations++
						truncated = true
					}
				}
			}
			if !diagnostic {
				if d.ToolErrors > 0 {
					var stats agent.TraceStats
					stats.AddSession(events)
					d.RetryStats = stats.RetryStats
				}
				if d.Truncations > 0 {
					d.UnreadRange = slices.Contains(review.ReviewReasons(t.Prompt, r.Answer, messages), "unread_range")
				}
			}
			if d.Passed && failure > 0 {
				d.RecoverySteps = steps - failure
			}
			if total != r.Usage || r.Validity == ValidityOK && (turns != 1 || steps != r.Steps || r.Grade.Passed != (r.Grade.Score == 1) || !checkGrade(ctx, t.Grader, r)) {
				errs[i] = fmt.Errorf("trace usage or grade mismatch %d", i)
			}
			out[i] = d
		}()
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return nil, nil, e
		}
	}
	if diagnostic {
		return rows, nil, nil
	}
	return rows, out, nil
}
