package rsi

import (
	_ "embed"
	"fmt"
	"go/format"
	"sort"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/rsi/reconcile"
)

// Experiments register a trusted renderer, target and mentor contract together.
// Runtime profiles choose among executable implementations, never Go source.
type experiment struct {
	component, mechanism, proposal string
	eligible                       func(string) bool
	render                         func(proposal) (string, []byte, error)
}

const aggregateHook = "aggregate"
const aggregateMechanism = `A fixed, optional in-memory client tool takes rows with group, optional complete key and signed integer value. It sorts groups, returns counts, sums, grand totals and duplicate count, and rejects conflicting repeated keys. It cannot read files or choose eligible rows. Your rule is added to its description. It adds no mandatory steps.`
const aggregateProposal = aggregateMechanism + `
Act as proposer. Design a transferable usage tip for a row aggregation tool. Explain how to prepare qualifying contributions before summing to avoid omissions or duplicate keys. Do not mandate use on unrelated tasks. Write one short English sentence, at most 40 words. No code, examples, file names, paths, task aliases, or numbers in the rule. Use only available task aliases in predictions. Return {"component":"client_tool","rule":"...","hypothesis":"...","predicted_affected":["T01"],"corrective":"...","preservative":"...","transfer":"..."}. If given a repair note, address it.`

var experiments = map[string]experiment{
	groupHook:     {"control_flow", groupMechanism, groupProposal, isGroupTarget, renderGroup},
	reconcileHook: {"control_flow", reconcileMechanism, reconcileProposal, reconcile.Eligible, renderReview},
	aggregateHook: {"client_tool", aggregateMechanism, aggregateProposal, func(string) bool { return true }, renderAggregate},
}

func HookNames() string {
	var names []string
	for key := range experiments {
		names = append(names, key)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

//go:embed aggregate/aggregate.go
var aggregateCode string

const aggregateTemplate = `
const usageTip = %s
type calculator struct{NoopPipeline}
func NewPipeline() Pipeline {return calculator{}}
func (calculator) RegisterExtraTools(r ToolRegistrar){
 _=r.Register(ExtraTool{Name:Name,InputSchema:Schema,Description:Description+usageTip,Run:Run})
}
`

func renderAggregate(p proposal) (string, []byte, error) {
	if p.Component != "client_tool" {
		return "", nil, fmt.Errorf("expected a client tool")
	}
	code := strings.Replace(aggregateCode, "package aggregate", "package hooks", 1)
	src, err := format.Source([]byte(code + fmt.Sprintf(aggregateTemplate, strconv.Quote(p.Rule))))
	return hookDir + "/pipeline.go", src, err
}
func renderGroup(p proposal) (string, []byte, error) {
	b, err := format.Source([]byte(fmt.Sprintf(groupTemplate, strconv.Quote(groupPattern), strconv.Quote(totalPattern), strconv.Quote(p.Rule))))
	return hookDir + "/pipeline.go", b, err
}
