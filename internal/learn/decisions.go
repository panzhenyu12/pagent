package learn

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const decisionPrompt = `Optionally add a consequential comparison to an effect:
"decision":{"impact":"changed|same|unknown","before":"earlier assistant plan excerpt","observation":"indexed result excerpt","next":3,"action":"later argument excerpt","check":"that later result excerpt","risk":"error|avoided","guidance":"guided|independent","user":"user advice excerpt"}.
Compare the actual choice with what was planned before the indexed action. Changed requires a visible earlier plan. Same requires an earlier plan or a specific user instruction already determining that choice. With no comparison point set impact=unknown, omit before and still assess a specific error or guidance when evidenced. Trace the observation to a later tool step with a shared identifier and fresh result. Include "same" when the user directed the method. Risk is optional: did the specific mistake addressed by this method occur or was it demonstrably avoided? Guidance is optional: guided requires procedural advice from the latest real user (quote it), independent requires positive evidence of self-direction. Never infer benefit from silence. All excerpts verbatim, 6+ characters.
`

// Only fingerprints, step numbers and model-selected categories are saved.
// The existing effect identifies the visible method and first action.
type decision struct {
	Rule, Session, Turn, Evidence string
	version                       string // populated at display time only
	At                            int64
	Step, Next                    int
	Impact, Risk, Guidance        string
	Tokens, ReviewTokens          int `json:",omitempty"`
}

func checkDecision(c assessment, cs []assessment, raw json.RawMessage) *decision {
	var d struct {
		Impact, Before, Observation, Action, Check, Risk, Guidance, User string
		Next                                                             int
	}
	if len(raw) == 0 || json.Unmarshal(raw, &d) != nil || d.Next <= c.action.Step {
		return nil
	}
	fresh := func(item assessment, q string) bool {
		a := item.action
		return decisionQuote(a.Result, q) && !strings.Contains(a.Arguments, q) && !strings.Contains(argumentText(a.Arguments), q) &&
			!strings.Contains(c.question, q) && !a.Saw(item.skill, q) && !(a.Failed && transient.MatchString(a.Result))
	}
	if !fresh(c, d.Observation) || strings.Contains(c.action.Result, d.Check) || strings.Contains(c.action.Arguments, d.Check) {
		return nil
	}
	guided := d.Guidance == "guided" && decisionQuote(c.question, d.User)
	knownGuidance := guided || d.Guidance == "independent" && d.User == ""
	knownRisk := d.Risk == "error" || d.Risk == "avoided"
	// Plans are comparison points only, never evidence of a result.
	switch d.Impact {
	case "changed", "same":
		if !(d.Impact == "same" && guided) && !priorPlan(c, d.Before) {
			return nil
		}
	case "unknown":
		// A task need not have a visible plan to exhibit a specific mistake.
		if !knownRisk && !knownGuidance {
			return nil
		}
	default:
		return nil
	}
	var found *decision
	for _, next := range cs {
		a := next.action
		if next.skill != c.skill || a.Step != d.Next || !decisionQuote(argumentText(a.Arguments), d.Action) || !fresh(next, d.Check) || !sharedScope(c.action, a) {
			continue
		}
		if found != nil {
			return nil // ambiguous parallel calls
		}
		first := observationHash(c.action.Tool, c.action.Arguments, c.action.Result)
		last := observationHash(a.Tool, a.Arguments, a.Result)
		found = &decision{Step: c.action.Step, Next: a.Step, Impact: d.Impact, Evidence: skill.Revision([]byte(first + last))}
		if knownRisk {
			found.Risk = d.Risk
		}
		if knownGuidance {
			found.Guidance = d.Guidance
		}
	}
	return found
}

func decisionQuote(text, q string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(q)) >= 6 && len(q) <= 256 && !ContainsSecret(q) && strings.Contains(text, q)
}

func priorPlan(c assessment, excerpt string) bool {
	step := 0
	for _, m := range c.turn {
		if m.Role != provider.RoleAssistant {
			continue
		}
		step++
		if step >= c.action.Step {
			break
		}
		if decisionQuote(m.Content, excerpt) {
			return true
		}
	}
	return false
}

// A model request can only reopen the normal evidence-checked planning
// pass. It never applies the suggested correction or supplies its proof.
func revisionRequests(effects []Effect, verified []*Proposal, catalog []skill.Skill) []string {
	var requests []string
	for _, e := range effects {
		if e.revisit == "" {
			continue
		}
		g, ok := findSkillByName(catalog, e.Name)
		if !ok || currentRevision(g) != e.Version {
			continue
		}
		handled := slices.ContainsFunc(verified, func(p *Proposal) bool {
			return p.SkillName == e.Name && slices.ContainsFunc(p.Changes, func(c Change) bool { return c.Target == e.revisit || c.Also == e.revisit })
		})
		if !handled {
			requests = append(requests, fmt.Sprintf("Reconsider %s method %q against current observations. Correct only a disproved assumption, otherwise skip.", e.Name, e.revisit))
		}
	}
	return requests
}

// Track actual targeted commits only. An edit is a new hypothesis, not a
// positive vote for the new rule or a transfer of the old rule's counters.
type methodCorrection struct {
	Before, After, Session string
	At                     int64
	Automatic              bool
}

func (f *Feedback) RecordCorrection(session string, p *Proposal, result *ApplyResult, automatic bool) error {
	if f == nil || p.Action != "merge" || !p.prepared || p.memory.Organized != "" || p.restore != nil || len(p.Changes) != len(p.notes) {
		return nil
	}
	var edits []methodCorrection
	for i, c := range p.Changes {
		if c.Kind == "correct" && p.notes[i].Evidence != "" {
			edits = append(edits, methodCorrection{
				Before: skill.Revision([]byte(c.Target)), After: skill.Revision([]byte(c.Text)),
				Session: skill.Revision([]byte(session)), At: time.Now().UTC().UnixNano(), Automatic: automatic,
			})
		}
	}
	if len(edits) == 0 {
		return nil
	}
	return f.update(func(all counters) {
		k := p.SkillName + "@" + result.Revision
		c := all[k]
		for _, edit := range edits {
			if !slices.ContainsFunc(c.Corrections, func(old methodCorrection) bool {
				return old.Before == edit.Before && old.After == edit.After && old.Session == edit.Session
			}) {
				c.Corrections = append(c.Corrections, edit)
			}
		}
		all[k] = c
	})
}

// Compare the first evidenced decision in each session for an unchanged
// method. Long conversations cannot supply both sides of a comparison.
func (all counters) progress(name string, timeline bool) []string {
	byRule := map[string][]decision{}
	var lines []string
	for key, c := range all {
		n, _, _ := strings.Cut(key, "@")
		if name != "" && n != name {
			continue
		}
		for _, d := range c.Decisions {
			id := n + "/" + d.Rule
			d.version = key
			byRule[id] = append(byRule[id], d)
		}
	}
	for id, events := range byRule {
		slices.SortFunc(events, func(a, b decision) int {
			return cmp.Or(cmp.Compare(a.At, b.At), strings.Compare(a.Turn, b.Turn))
		})
		seen := map[string]bool{}
		unique := events[:0]
		for _, d := range events {
			label := "inferred"
			if seen[d.Evidence] {
				label = "repeat evidence, excluded"
			} else {
				seen[d.Evidence] = true
				unique = append(unique, d)
			}
			if timeline {
				lines = append(lines, fmt.Sprintf("%s %s · method %s · session %s · step %d→%d · %s %s · risk %s · guidance %s", reviewTime(d.At), d.version, d.Rule, d.Session, d.Step, d.Next, label, d.Impact, cmp.Or(d.Risk, "unknown"), cmp.Or(d.Guidance, "unknown")))
			}
		}
		byRule[id] = unique
		if !timeline {
			lines = append(lines, id+" · "+trend(unique))
		}
	}
	for key, c := range all {
		n, _, _ := strings.Cut(key, "@")
		if name != "" && n != name {
			continue
		}
		for _, edit := range c.Corrections {
			var later []decision
			for _, d := range byRule[n+"/"+edit.After] {
				if d.At > edit.At && d.Session != edit.Session {
					later = append(later, d)
				}
			}
			kind := "confirmed"
			if edit.Automatic {
				kind = "auto-merged"
			}
			status := "awaiting later session"
			if len(later) > 0 {
				status = trend(later)
			}
			lines = append(lines, fmt.Sprintf("%s %s · %s correction %s→%s · %s", reviewTime(edit.At), key, kind, edit.Before, edit.After, status))
		}
	}
	slices.Sort(lines)
	return lines
}

func reviewTime(at int64) string { return time.Unix(0, at).UTC().Format(time.RFC3339Nano) }

func trend(events []decision) string {
	seen := map[string]bool{}
	var first decision
	var changed, comparisons, errors, risks, guided, guidance, tokens, costs, review, reviews int
	for _, d := range events {
		if seen[d.Session] {
			continue
		}
		seen[d.Session] = true
		if len(seen) == 1 {
			first = d
			continue
		}
		if d.Impact != "unknown" {
			comparisons++
		}
		if d.Impact == "changed" {
			changed++
		}
		if d.Risk != "" {
			risks++
		}
		if d.Risk == "error" {
			errors++
		}
		if d.Guidance != "" {
			guidance++
		}
		if d.Guidance == "guided" {
			guided++
		}
		if d.ReviewTokens > 0 {
			review += d.ReviewTokens
			reviews++
		}
		if d.Tokens > 0 {
			tokens += d.Tokens
			costs++
		}
	}
	s := fmt.Sprintf("first session (inferred) %s · risk %s · guidance %s", first.Impact, cmp.Or(first.Risk, "unknown"), cmp.Or(first.Guidance, "unknown"))
	if first.Tokens > 0 {
		s += fmt.Sprintf(" · task tokens %d", first.Tokens)
	}
	if first.ReviewTokens > 0 {
		s += fmt.Sprintf(" · review tokens %d", first.ReviewTokens)
	}
	if len(seen) == 1 {
		return s + " · no cross-session comparison"
	}
	rate := func(n, total int) string {
		if total == 0 {
			return "unknown"
		}
		return fmt.Sprintf("%d/%d", n, total)
	}
	s += fmt.Sprintf(" · later sessions changed %s · errors %s · guided %s", rate(changed, comparisons), rate(errors, risks), rate(guided, guidance))
	if costs > 0 {
		s += fmt.Sprintf(" · avg task tokens %d (n=%d)", tokens/costs, costs)
	}
	if reviews > 0 {
		s += fmt.Sprintf(" · avg review tokens %d (n=%d)", review/reviews, reviews)
	}
	return s
}
