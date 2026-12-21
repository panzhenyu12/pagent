package rsi

import (
	"context"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type proposal struct {
	Component    string   `json:"component"`
	Rule         string   `json:"rule"`
	Hypothesis   string   `json:"hypothesis"`
	Predicted    []string `json:"predicted_affected"`
	Corrective   string   `json:"corrective"`
	Preservative string   `json:"preservative"`
	Transfer     string   `json:"transfer"`
}

func (r *round) propose(ctx context.Context, n int, a analysis, aliases []string, current string, previous *proposal, repair string, allowHook bool) (proposal, error) {
	data := struct {
		Analysis       analysis
		AvailableTasks []string
		CurrentPrompt  string
		AllowHook      bool
		Previous       *proposal
		Repair         string
		Schedule       Schedule
	}{a, aliases, current, allowHook, previous, repair, r.result.Schedule}
	var p proposal
	if r.opt.Hook == reconcileHook {
		err := r.ask(ctx, fmt.Sprintf("proposal-%d", n), reconcileProposal, data, &p)
		return p, err
	}
	if r.opt.Hook == groupHook {
		err := r.ask(ctx, fmt.Sprintf("proposal-%d", n), groupProposal, data, &p)
		return p, err
	}
	err := r.ask(ctx, fmt.Sprintf("proposal-%d", n), `Act as proposer. Produce exactly one transferable edit. No abort. Prefer improving the general reasoning procedure for the largest failure cluster. Never claim to know a hidden correct answer. Choose component "prompt" for a single English instruction appended to the system prompt, or "control_flow" only if AllowHook is true AND multiline formatting errors under a single-line constraint are the main issue. That hook issues your instruction once when such a mismatch is observed. No arbitrary code. Use no example values, domain literals, dataset names, task aliases or file names inside the rule. Limit rule to one line, at most 420 characters, ideally 35-55 words. Do not restate existing rules; give a concrete operation. Avoid additional calls or verbose output. Return {"component":"prompt","rule":"...","hypothesis":"...","predicted_affected":["T01"],"corrective":"how it corrects a failure","preservative":"why a success stays correct","transfer":"how it helps a different domain"}. All predictions must refer to available aliases. If given a repair note, address it.`, data, &p)
	return p, err
}

// The mentor supplies prose, never a path, shell command or Go source.
// Hook changes use a single audited template with a quoted string literal.
const hookTemplate = `package hooks
import ("context";"strings")

type singleLineReview struct{ NoopPipeline }
func NewPipeline() Pipeline {return singleLineReview{}}
func (singleLineReview) BeforeComplete(_ context.Context,v CompleteView) CompleteAdvice{
 if v.Bounces==0 && strings.ContainsAny(strings.TrimSpace(v.Answer),"\r\n") &&
 (strings.Contains(v.UserInput,"仅输出一行") || strings.Contains(strings.ToLower(v.UserInput),"single line")) {
   return CompleteAdvice{BouncePrompt:%s}
 }
 return CompleteAdvice{}
}
`

func renderEdit(p proposal, current, hook string) (string, []byte, error) {
	if hook == reconcileHook {
		return renderReview(p)
	}
	if hook == groupHook {
		if p.Component != "control_flow" {
			return "", nil, fmt.Errorf("expected control_flow for grouped totals")
		}
		b, err := format.Source([]byte(fmt.Sprintf(groupTemplate, strconv.Quote(groupPattern), strconv.Quote(totalPattern), strconv.Quote(p.Rule))))
		return hookDir + "/pipeline.go", b, err
	}
	switch p.Component {
	case "prompt":
		return "harness/system_prompt.md", []byte(strings.TrimRight(current, "\n") + "\n" + p.Rule + "\n"), nil
	case "control_flow":
		b, err := format.Source([]byte(fmt.Sprintf(hookTemplate, strconv.Quote(p.Rule))))
		return hookDir + "/pipeline.go", b, err
	}
	return "", nil, fmt.Errorf("unsupported component")
}

func writeEdit(dir, path string, data []byte) error {
	if !editable(path) || filepath.Clean(path) != path {
		return fmt.Errorf("invalid edit target")
	}
	target := filepath.Join(dir, path)
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("expected existing regular edit target")
	}
	return os.WriteFile(target, data, 0644)
}
