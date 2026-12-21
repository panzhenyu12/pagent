package rsi

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

const groupHook = "grouped-totals"
const groupPattern = `(?i)分组|各组|每组|按组|\b(group(?:ed)? by|per group|each group|grouped)\b`
const totalPattern = `(?i)总和|求和|合计|总计|加总|\b(sums?|totals?|summed)\b`

var groupRE = regexp.MustCompile(groupPattern)
var totalRE = regexp.MustCompile(totalPattern)

func isGroupTarget(s string) bool { return groupRE.MatchString(s) && totalRE.MatchString(s) }

const groupMechanism = `The fixed control_flow hook appends one conditional user note at the start of a turn matching both grouping and sum keywords in English or Chinese. No extra call, bounce or change to tools. The trigger is lexical, so the note must only apply to requests for grouped calculations.`
const groupProposal = groupMechanism + `
Act as proposer for a bounded L2 experiment. A previous grouped aggregation omitted a qualifying contribution even though it was retrieved. This does not establish the cause. Design one concise transferable check to prevent omitted or double-counted contributions. Respect the complete key, filters and ordering in the request. Consider reconciling group counts and subtotals to independent totals. Do not add calls or output. Only available aliases can trigger this hook. Return {"component":"control_flow","rule":"...","hypothesis":"...","predicted_affected":["T01"],"corrective":"...","preservative":"...","transfer":"..."}. Use at most 45 English words in the single-line rule. Make it conditional on a grouped calculation. No examples, data-specific labels, file names, aliases, paths, code or hidden answers in the rule. If given a repair note, address it.`

// The policy sees a quoted note only. The controller owns all Go code and
// supplies the exact same patterns used for eligibility and trace validation.
const groupTemplate = `package hooks
import ("context";"regexp")

type groupReview struct {
 NoopPipeline
 group,total *regexp.Regexp
}
func NewPipeline() Pipeline {
 return groupReview{group:regexp.MustCompile(%s),total:regexp.MustCompile(%s)}
}
func (p groupReview) BeforeModelCall(_ context.Context,v ModelCallView) ModelCallAdvice {
 if v.TurnStart && !v.DisableToolUse && p.group.MatchString(v.UserInput) && p.total.MatchString(v.UserInput) {
  return ModelCallAdvice{AppendUserNotes:%s}
 }
 return ModelCallAdvice{}
}
`

func (r *round) checkHookBase() error {
	src, err := gitRead(r.inc, "show", "HEAD:"+hookDir+"/pipeline.go")
	if err != nil {
		return err
	}
	if !strings.Contains(src, "func NewPipeline() Pipeline { return NoopPipeline{} }") {
		return fmt.Errorf("%s needs an unused pipeline", r.opt.Hook)
	}
	tasks, err := loadSuite(r.inc, r.opt.Split, false, r.opt.Engineering)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if experiments[r.opt.Hook].eligible(task.Prompt) {
			return nil
		}
	}
	return fmt.Errorf("no eligible task for this hook")
}

// A structural bonus requires evidence that the edit ran. Also reject a
// misplaced, repeated, missing, failed or unrelated injection.
func verifyGroupHook(rows []TrialResult, rule string) (int, error) {
	hits := 0
	for _, row := range rows {
		if row.Validity == ValidityInfraFailure {
			continue
		}
		events, err := agent.LoadAllSessionEvents(row.TracePath)
		if err != nil {
			return 0, err
		}
		injected, eligible, started, seen := false, false, false, false
		for _, ev := range events {
			if ev.Step != nil {
				started = true
			}
			if ev.HookFailure != "" {
				return 0, fmt.Errorf("hook failed on %s#%d", row.TaskID, row.TrialIdx)
			}
			if ev.Type != agent.EventMessage || ev.Message == nil {
				continue
			}
			if ev.Origin == agent.OriginUser && ev.Message.Role == provider.RoleUser {
				seen = true
				eligible = isGroupTarget(ev.Message.Content)
			}
			if ev.Origin == agent.OriginHook {
				if started || !eligible || injected || ev.OriginSubtype != agent.SubtypeBeforeModel || ev.Message.Role != provider.RoleUser || ev.Message.Content != strings.TrimSpace(rule) {
					return 0, fmt.Errorf("unexpected hook on %s#%d", row.TaskID, row.TrialIdx)
				}
				injected = true
			}
		}
		if row.Validity == ValidityOK && (!seen || !started || eligible != injected) {
			return 0, fmt.Errorf("missing input or hook on %s#%d", row.TaskID, row.TrialIdx)
		}
		if injected && started {
			hits++
		}
	}
	if hits == 0 {
		return 0, fmt.Errorf("no measured hook activation")
	}
	return hits, nil
}
