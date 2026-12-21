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
)

// No free-form strings from a prompt, tool, model output, grader or trace
// cross this boundary. Only fixed feature names and measurements are sent.
type digest struct {
	Alias           string   `json:"alias"`
	Features        []string `json:"features"`
	GroupTarget     bool     `json:"group_target,omitempty"`
	Passed          bool     `json:"passed"`
	Steps           int      `json:"steps"`
	Reads           int      `json:"reads"`
	Searches        int      `json:"searches"`
	Truncations     int      `json:"truncations"`
	AnswerTruncated bool     `json:"answer_truncated,omitempty"`
	StoppedByGuard  bool     `json:"stopped_by_guard,omitempty"`
	ToolErrors      int      `json:"tool_errors"`
	MultiLine       bool     `json:"multiline"`
	Input           int      `json:"input"`
	Output          int      `json:"output"`
	Units           int      `json:"units"`
}

func features(prompt string) []string {
	var out []string
	for _, f := range []struct{ kind, keywords string }{
		{"ordered_events", "先|之前|之后|顺序|升序|before|after"},
		{"repeated_updates", "重复|重复激活|repeated"},
		{"reversal", "撤销|移除|undo|revert"},
		{"conditional_exclusion", "忽略|排除|ignore|exclude"},
		{"timing", "秒|时刻|截止|deadline"},
		{"first_occurrence", "首次|第一次|first"},
		{"most_recent", "最近|最后一次|most recent"},
		{"latest_state", "最后|最新|最大|latest"},
		{"boundary", "超过|以内|小于|大于|不含|含边界|截止"},
		{"grouped_total", "总和|合计|求和|分组|sum"},
		{"exact_output", "一行|分隔|仅输出|single line"},
	} {
		for _, word := range strings.Split(f.keywords, "|") {
			if strings.Contains(strings.ToLower(prompt), word) {
				out = append(out, f.kind)
				break
			}
		}
	}
	return out
}

// Check a batch against its immutable suite, commit, policy and trace before
// trusting a previously completed stage. Never follow a trial's arbitrary path.
func auditBatch(ctx context.Context, dir, commit, fp string, tasks []TaskSpec, k int, diagnostic bool) ([]TrialResult, []digest, error) {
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
			r.PolicyModel != "deepseek-flash" || r.PolicyProvider != "openai_responses" || r.Thinking != provider.ThinkingHigh || r.Temperature != nil || r.Limits != "10/90000/4/8192" || validateTrial(r) != nil {
			return nil, nil, fmt.Errorf("mismatched trial or protocol at row %d", i)
		}
	}
	for i, r := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := tasks[i/k]
			d := digest{
				Alias: fmt.Sprintf("T%02d", 1+i/k), Features: features(t.Prompt),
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
			turns := 0
			for _, ev := range events {
				if ev.Step != nil {
					total = total.Add(ev.Step.Usage)
					if ev.Step.Model != r.PolicyModel || ev.Step.Provider != r.PolicyProvider || ev.Step.Thinking != "high" {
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
				for _, res := range ev.Message.ToolResults {
					switch res.ToolName {
					case "rg_search":
						d.Searches++
					case "read_file", "read_artifact":
						d.Reads++
					}
					if res.IsError {
						d.ToolErrors++
					}
					if strings.Contains(res.Content, "[output truncated:") || strings.Contains(res.Content, "[rg_search truncated") {
						d.Truncations++
					}
				}
			}
			if total != r.Usage || r.Validity == ValidityOK && (turns != 1 || r.Grade.Passed != (r.Grade.Score == 1) || Grade(ctx, t.Grader, "", r.Answer).Score != r.Grade.Score) {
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
