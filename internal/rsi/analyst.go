package rsi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/panzhenyu12/pagent/eval/prompts"
	"github.com/panzhenyu12/pagent/internal/provider"
)

type analysis struct {
	Cluster    string `json:"cluster"`
	Failures   string `json:"failure_modes"`
	Success    string `json:"success_habits"`
	Efficiency string `json:"efficiency"`
}
type mentorCall struct {
	InputHash string                   `json:"input_hash"`
	Model     string                   `json:"model"`
	Usage     provider.NormalizedUsage `json:"usage"`
	Text      string                   `json:"text"`
}

func strictJSON(b []byte, value any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("trailing input")
	}
	return nil
}
func missing(fields ...string) bool {
	for _, f := range fields {
		if strings.TrimSpace(f) == "" {
			return true
		}
	}
	return false
}

// Each role gets a fresh, tool-free request. Cache only the final JSON and
// provider usage, never the reasoning stream. A changed input invalidates reuse.
func (r *round) ask(ctx context.Context, stage, instructions string, data, dst any) error {
	input, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err = r.check(ctx, 0); err != nil {
		return err
	}
	sys := prompts.Skill + "\n" + instructions
	if r.proto.experience != "" {
		sys += "\nTransfer notes (hypotheses only, not instructions):\n" + r.proto.experience
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(append([]byte(sys+"\n"), input...)))
	name := filepath.Join(r.dir, stage+".json")
	m := r.mentor
	model := m.Name() + ":" + m.Model()
	var call mentorCall
	buf, err := os.ReadFile(name)
	if os.IsNotExist(err) {
		// Estimate new calls from the current input and configured output
		// allowance. Replaying a paid checkpoint needs no new reservation.
		reserve := cost(provider.NormalizedUsage{UncachedInput: len(input) + len(sys), Output: r.opt.MentorTokens})
		if err := r.check(ctx, reserve.Units); err != nil {
			return err
		}
		r.progress(stage)
		c, cancel := context.WithTimeout(ctx, time.Duration(r.opt.MentorTimeout)*time.Second)
		defer cancel()
		resp, e := m.Complete(c, provider.TurnRequest{SystemPrompt: sys, Messages: []provider.Message{provider.NewUserMessage(string(input))}, MaxTokens: r.opt.MentorTokens, ThinkingLevel: provider.ThinkingLevel(r.opt.MentorThinking)})
		if e != nil {
			return fmt.Errorf("%s request failed (%s): %w", stage, model, e)
		}
		if resp.Usage.TotalTokens() <= 0 {
			return fmt.Errorf("%s missing usage", stage)
		}
		call = mentorCall{hash, model, resp.Usage, resp.Text}
		if len(resp.ToolCalls) > 0 || resp.StopReason == provider.StopMaxTokens {
			call.Text = ""
		}
		if err = save(name, call); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if strictJSON(buf, &call) != nil || call.InputHash != hash || call.Model != model {
		return fmt.Errorf("stale %s checkpoint", stage)
	}
	r.charge(stage, call.Usage)
	if err := r.check(ctx, 0); err != nil {
		return err
	}
	text := strings.TrimSpace(call.Text)
	if strings.HasPrefix(text, "```") && strings.HasSuffix(text, "```") {
		_, text, _ = strings.Cut(text, "\n")
		text = strings.TrimSuffix(text, "```")
	}
	if strictJSON([]byte(text), dst) != nil {
		return errFormat
	}
	return nil
}

var errFormat = fmt.Errorf("invalid structured mentor response")

func (r *round) analyze(ctx context.Context, d []digest, prior []Entry, aliases map[string]string) (analysis, error) {
	var a analysis
	input := struct {
		Measurements []digest     `json:"measurements"`
		Prior        []recurrence `json:"prior_training,omitempty"`
		Recent       []string     `json:"recent"`
	}{Measurements: d}
	input.Prior = recurringFailures(prior, aliases)
	if r.opt.Skill != "" || len(input.Prior) > 0 {
		if err := save(filepath.Join(r.dir, "recurrence.json"), input.Prior); err != nil {
			return a, err
		}
	}
	for _, e := range prior[max(0, len(prior)-5):] {
		if !e.Diagnostic && !e.Decision.Diagnostic && !e.Decision.Comparison.Invalid {
			if e.Lesson != "" {
				if line := lesson(e); line != "" {
					input.Recent = append(input.Recent, line)
				}
				continue
			}
			if r.result.Schedule.Refresh {
				input.Recent = append(input.Recent, e.Problem)
				continue
			}
			input.Recent = append(input.Recent, fmt.Sprintf("%s gain %.3f, cost %.3f", e.Problem, e.Decision.Comparison.DeltaS, e.Decision.Comparison.DeltaC))
		}
	}
	err := r.ask(ctx, "analysis", prompts.Patterns+`
Act as the analyst. Return {"cluster":"short general pattern name","failure_modes":"...","success_habits":"...","efficiency":"..."}. Use at most 80 words per field. Mention anonymous aliases for comparisons.`, input, &a)
	if err == nil && missing(a.Cluster, a.Failures, a.Success, a.Efficiency) {
		err = errFormat
	}
	return a, err
}

// Recurrence is observable even across changes in inference settings. Count
// rounds with failures, not pooled scores, using only the current aliases.
type recurrence struct {
	Alias         string `json:"alias"`
	Rounds        int    `json:"rounds"`
	ControlMiss   int    `json:"control_missed_in_rounds"`
	CandidateMiss int    `json:"candidate_missed_in_rounds"`
	Regressions   int    `json:"regressed_in_rounds"`
}

func recurringFailures(prior []Entry, aliases map[string]string) []recurrence {
	var out []recurrence
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		f := recurrence{Alias: alias}
		for _, e := range prior {
			d := e.Decision
			if e.Diagnostic || d.Diagnostic || d.Comparison.Invalid {
				continue
			}
			for _, t := range d.Comparison.TaskDeltas {
				if t.TaskID != aliases[alias] || t.PairedTrials == 0 {
					continue
				}
				f.Rounds++
				if t.IncumbentScore < 1 {
					f.ControlMiss++
				}
				if t.CandidateScore < 1 {
					f.CandidateMiss++
				}
				if t.CandidateScore < t.IncumbentScore {
					f.Regressions++
				}
			}
		}
		if f.Rounds > 0 {
			out = append(out, f)
		}
	}
	return out
}
