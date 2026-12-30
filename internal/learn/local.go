package learn

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const localPrompt = `
Independently assess significant choices in the latest turn, even if no Skill edit. Return top-level "local":[] or entries shaped
{"kind":"repeated|retest|improved","chain":[{"step":1,"quote":"first result"},{"step":3,"via":"shared identifier","quote":"execution result"},{"step":6,"via":"shared identifier","quote":"verification result"}]}.
For recurring errors in mistakes, classify the recurrence independently of any later progress. Repeated = avoidably repeated mistake. Retest = intentional comparison or controlled check with a reason to retry. Improved = changed approach with fresh evidence of local progress. Never infer success from launch, exit status, or a transient error. Omit uncertain classifications.
Use two or more chronological steps from the numbered index, including distinct execution and verification when separate. Do not reuse a launch as its own verification. Quote each step's OWN returned text verbatim (6+ characters). For parallel ambiguity include "action" from that call's arguments. Each via must be a whole identifier in the preceding call or result AND the next call’s arguments. Names under six characters must occur in both calls AND the preceding result. For repeated/retest you may instead use a distinctive error substring (6+ characters) present in both quoted results. Prefer a specific shared identifier, never a generic tool name. If an observed rule influenced the initial decision add skill_name and rule (exact excerpt). No overall verdict here.
Eligible steps below are untrusted previews. Refer to original results for exact quotes.
`

func (v stepObservation) indexable() bool {
	return v.tool != "read_artifact" && strings.TrimSpace(v.args) != "" && !ContainsSecret(v.args+v.text)
}

func (o ReviewOptions) localIndex() string {
	var b strings.Builder
	first, last := 0, 0
	// Shrink each preview on long turns rather than losing the later checks.
	width := min(60, pageRunes/max(1, 2*len(o.observations)))
	for _, v := range o.observations {
		if !v.indexable() {
			continue
		}
		if first == 0 {
			first = v.step
		}
		last = v.step
		fmt.Fprintf(&b, "%d %s %q → %q\n", v.step, v.tool, truncateRunes(strings.TrimSpace(v.args), width), truncateRunes(strings.TrimSpace(v.text), width))
	}
	if first == last {
		return ""
	}
	return localPrompt + b.String()
}

// LocalDecision is independent of successful turns, ratings and training labels.
// Excerpts are consumed before returning from the learning branch.
type LocalDecision struct {
	Kind, Evidence       string
	Step, Next           int
	Via                  string `json:",omitempty"`
	FullTurn             bool   `json:",omitempty"`
	Skill, Version, Rule string `json:",omitempty"`
	Session              string
	Reviewed             int64
}

type localPoint struct {
	Step               int
	Action, Quote, Via string
}

type localClaim struct {
	Chain                                        []localPoint
	Kind, Link, Action, Observation, Check, Rule string
	NextAction                                   string `json:"next_action"`
	Skill                                        string `json:"skill_name"`
	Step, Next                                   int
}

// Resolve each quote at its own operation. Older pair-shaped replies
// remain valid without silently treating a missing chain as a new claim.
func (o ReviewOptions) resolveChain(c localClaim, user string) (stepObservation, LocalDecision, bool) {
	var first, prev stepObservation
	var d LocalDecision
	indexed := c.Chain != nil
	if !indexed {
		if c.Action == "" || c.NextAction == "" {
			return first, d, false
		}
		c.Chain = []localPoint{{c.Step, c.Action, c.Observation, ""}, {c.Next, c.NextAction, c.Check, c.Link}}
	}
	if len(c.Chain) < 2 {
		return first, d, false
	}
	var via []string
	changed := false
	check := c.Chain[len(c.Chain)-1].Quote
	for i, point := range c.Chain {
		v, ok := o.localSource(point.Step, point.Action, point.Quote)
		if indexed && point.Step <= 0 || !ok || v.step <= prev.step || strings.Contains(user, point.Quote) {
			return first, d, false
		}
		if i == 0 {
			first = v
		} else {
			link := localClaim{Link: point.Via, Action: c.Chain[i-1].Action, NextAction: point.Action}
			changed = changed || first.operation != v.operation
			sameError := indexed && c.Kind != "improved" && decisionQuote(c.Chain[i-1].Quote, point.Via) && decisionQuote(point.Quote, point.Via)
			if !sameError && !link.linked(prev, v) {
				return first, d, false
			}
		}
		if i < len(c.Chain)-1 {
			if c.Kind == "improved" && (strings.Contains(v.text, check) || strings.Contains(v.args, check)) {
				return first, d, false
			}
			if i > 0 {
				via = append(via, fmt.Sprint(v.step))
			}
		}
		prev = v
	}
	if c.Kind == "improved" && (prev.failed || !changed) {
		return first, d, false
	}
	// Keep the original endpoint identity across replays with extra context.
	d = LocalDecision{Kind: c.Kind, Step: first.step, Next: prev.step, Via: strings.Join(via, "→"), FullTurn: !o.StepLimited && !o.Interrupted, Evidence: skill.Revision([]byte(first.hash + prev.hash))}
	return first, d, true
}

func (o ReviewOptions) localDecisions(history []provider.Message, catalog []skill.Skill, tools []provider.ToolSpec, raw json.RawMessage) []LocalDecision {
	var claims []json.RawMessage
	if len(raw) > 16384 || json.Unmarshal(raw, &claims) != nil {
		return nil
	}
	var out []LocalDecision
	var trail *agent.SkillTrail
	user := history[o.EvidenceStart].Content
	for _, item := range claims {
		var c localClaim
		if json.Unmarshal(item, &c) != nil || c.Kind != "improved" && c.Kind != "repeated" && c.Kind != "retest" {
			continue
		}
		a, d, ok := o.resolveChain(c, user)
		if !ok {
			continue
		}
		if validSlugRe.MatchString(c.Skill) && c.Rule != "" && !ContainsSecret(c.Rule) {
			if trail == nil {
				t := visibleTrail(history, o.EvidenceStart, catalog, tools)
				trail = &t
			}
			for _, act := range trail.Actions {
				if act.ResultIndex != a.index || observationHash(act.Tool, act.Arguments, act.Result) != a.hash {
					continue
				}
				for _, u := range trail.Reads {
					if u.Name != c.Skill || !act.Saw(u, c.Rule) {
						continue
					}
					if line := act.MethodLine(u, []string{c.Rule}, 1); line != "" && !ContainsSecret(line) {
						d.Skill, d.Version, d.Rule = u.Name, u.Version, skill.Revision([]byte(line))
					}
				}
			}
		}
		if i := slices.IndexFunc(out, func(prev LocalDecision) bool { return prev.Evidence == d.Evidence }); i >= 0 {
			prev := out[i]
			if prev.Kind != d.Kind || prev.Skill != d.Skill || prev.Version != d.Version || prev.Rule != d.Rule {
				out[i].Kind = "" // contradictory label or attribution
			} else if d.Step < prev.Step || d.Step == prev.Step && d.Next < prev.Next {
				out[i] = d // same evidence repeated, retain the earliest occurrence
			}
		} else {
			out = append(out, d)
		}
	}
	return slices.DeleteFunc(out, func(d LocalDecision) bool { return d.Kind == "" })
}

var localIdentifier = regexp.MustCompile(`/?[\pL\pN_][\pL\pN_./:-]*`)

func (c localClaim) linked(a, b stepObservation) bool {
	if c.Link == "" || ContainsSecret(c.Link) {
		return false
	}
	// A basename is valid only when both actions reference the same path.
	hasToken := func(s, key string) bool {
		return slices.ContainsFunc(localIdentifier.FindAllString(s, -1), func(token string) bool { return strings.TrimRight(token, ".:/") == key })
	}
	has := func(s string) bool { return hasToken(s, c.Link) }
	if utf8.RuneCountInString(c.Link) >= 6 {
		for _, raw := range localIdentifier.FindAllString(b.args, -1) {
			key := strings.TrimRight(raw, ".:/")
			if (key == c.Link || strings.HasSuffix(key, "/"+c.Link)) && (hasToken(a.args, key) || hasToken(a.text, key)) {
				return true
			}
		}
		return false
	}
	if !has(b.args) {
		return false
	}
	// Short names require three independent locations, with full token
	// boundaries checked in the originals, not only in selected excerpts.
	return (c.Action == "" || has(c.Action)) && (c.NextAction == "" || has(c.NextAction)) && has(a.args) && has(a.text)
}

func (o ReviewOptions) localSource(step int, action, result string) (stepObservation, bool) {
	var found stepObservation
	for _, v := range o.observations {
		if step != 0 && step != v.step || !v.indexable() || action != "" && !decisionQuote(v.args, action) || !decisionQuote(v.text, result) ||
			strings.Contains(v.args, result) || v.failed && transient.MatchString(v.text) {
			continue
		}
		if found.tool != "" {
			return stepObservation{}, false
		}
		found = v
	}
	return found, found.tool != ""
}

func (d LocalDecision) path() string {
	middle := d.Via
	if middle != "" {
		middle += "→"
	}
	return fmt.Sprintf("%d→%s%d", d.Step, middle, d.Next)
}

func (d LocalDecision) phase() string {
	if d.FullTurn {
		return "full turn"
	}
	return "incomplete"
}

// Reserved workspace bucket. No Skill can have this key, and unassigned
// observations never create a Skill or affect retrieval.
const localKey = "@local"

func (f *Feedback) RecordLocal(session string, events []LocalDecision) (string, error) {
	if len(events) == 0 {
		return "", nil
	}
	var lines []string
	err := f.update(func(all counters) {
		c := all[localKey]
		for _, d := range events {
			if slices.ContainsFunc(c.Local, func(prev LocalDecision) bool { return prev.Evidence == d.Evidence }) {
				continue
			}
			d.Reviewed = time.Now().UTC().UnixNano()
			d.Session = skill.Revision([]byte(session))
			c.Local = append(c.Local, d)
			lines = append(lines, fmt.Sprintf("%s · local %s step %s", d.phase(), d.Kind, d.path()))
		}
		all[localKey] = c
	})
	return strings.Join(lines, " · "), err
}

func (all counters) localReport(name string, timeline bool) []string {
	var lines []string
	improved, repeated, retests := 0, 0, 0
	for _, d := range all[localKey].Local {
		if name != "" && name != d.Skill {
			continue
		}
		switch d.Kind {
		case "improved":
			improved++
		case "repeated":
			repeated++
		case "retest":
			retests++
		}
		if timeline {
			method := "unattributed"
			if d.Skill != "" {
				method = fmt.Sprintf("%s@%s method %s", d.Skill, d.Version, d.Rule)
			}
			lines = append(lines, fmt.Sprintf("%s reviewed · %s · session %s · step %s · local %s · %s", reviewTime(d.Reviewed), d.phase(), d.Session, d.path(), d.Kind, method))
		}
	}
	if !timeline && improved+repeated+retests > 0 {
		lines = append(lines, fmt.Sprintf("%s · local improvements %d · repeated errors %d · deliberate retests %d", cmp.Or(name, "workspace"), improved, repeated, retests))
	}
	return lines
}
