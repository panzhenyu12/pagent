package rsi

import (
	_ "embed"
	"fmt"
	"go/format"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/rsi/reconcile"
)

const reconcileHook = "reconcile-totals"

const reconcileMechanism = `This fixed control_flow hook runs only at BeforeComplete on explicitly grouped integer counts and subtotals. It issues at most one review when a draft contains a duplicate group, an impossible count, or a discrepancy against an explicitly requested grand total row. It prepends a short description of the conflict to your note. It cannot infer missing contributions from plausible rows without a reference. No tools, hidden data or grading information are available to the hook.`
const reconcileProposal = reconcileMechanism + `
Propose only the short review note for this bounded L2 experiment. Resolve the indicated contradiction from existing evidence, preserving filters, valid rows and requested output. Do not request tools, explanations, additional output fields or blind adjustment to a total. Use only available task aliases for predictions. Use at most 45 English words in a single-line rule. No examples, data-specific labels, file names, aliases, paths, code or hidden answers in the rule. Return {"component":"control_flow","rule":"...","hypothesis":"...","predicted_affected":["T01"],"corrective":"...","preservative":"...","transfer":"..."}. If given a repair note, address it.`

// Embed the same code the controller runs. The isolated parent predates
// this package and only its editable pipeline.go may change.
//
//go:embed reconcile/check.go
var reconcileSource string

const reviewTemplate = `
const reviewNote = %s

type totalReview struct{ NoopPipeline }
func NewPipeline() Pipeline { return totalReview{} }
func (totalReview) BeforeComplete(ctx context.Context, v CompleteView) CompleteAdvice {
 if v.Bounces == 0 && ctx.Err()==nil {
  if r:=Check(v.UserInput,v.Answer); r.Reason!="" {
   return CompleteAdvice{BouncePrompt:r.Reason+" "+reviewNote}
  }
 }
 return CompleteAdvice{}
}
`

func renderReview(p proposal) (string, []byte, error) {
	if p.Component != "control_flow" {
		return "", nil, fmt.Errorf("expected control_flow for total reconciliation")
	}
	src := strings.Replace(reconcileSource, "package reconcile", "package hooks\nimport \"context\"", 1)
	b, err := format.Source([]byte(src + fmt.Sprintf(reviewTemplate, strconv.Quote(p.Rule))))
	return hookDir + "/pipeline.go", b, err
}

func (o EvolutionOptions) target(prompt string) bool {
	if o.Hook == reconcileHook {
		return reconcile.Eligible(prompt)
	}
	return isGroupTarget(prompt)
}
