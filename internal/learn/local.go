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

const localPrompt = `Assess consequential pairs in the latest unfinished turn independently of Skill edits. Include top-level "local" even on skip, [] if none. Example shape:
{"local":[{"kind":"improved|repeated","link":"shared identifier","action":"first argument excerpt","observation":"first result excerpt","next_action":"later argument excerpt","check":"later result excerpt"}]}.
Improved requires a changed choice and a fresh check resolving a specific local issue. Repeated means the same error recurred, not a deliberate test or transient failure. Check the actual results, not just exit codes. Use distinct verbatim excerpts of 6+ characters. Link by a whole identifier from the first operation or result and later arguments. Short identifiers must occur in both quoted actions and the first result. For ambiguous excerpts add step and next (assistant batches starting at 1). Only if a visible method influenced this choice add skill_name and rule (exact excerpt). Omit uncertain pairs. No task verdict.
`

// LocalDecision is independent of successful turns, ratings and training labels.
// Excerpts are consumed before returning from the learning branch.
type LocalDecision struct {
	Kind, Evidence       string
	Step, Next           int
	Skill, Version, Rule string `json:",omitempty"`
	Session              string
	Reviewed             int64
}

type localClaim struct {
	Kind, Link, Action, Observation, Check, Rule string
	NextAction                                   string `json:"next_action"`
	Skill                                        string `json:"skill_name"`
	Step, Next                                   int
}

func (o ReviewOptions) hasLocalPair() bool {
	first := 0
	for _, v := range o.observations {
		if v.tool == "read_artifact" || len(v.args) < 6 {
			continue
		}
		if first != 0 && v.step > first {
			return true
		}
		first = v.step
	}
	return false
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
		if json.Unmarshal(item, &c) != nil || c.Kind != "improved" && c.Kind != "repeated" {
			continue
		}
		a, ok := o.localSource(c.Step, c.Action, c.Observation)
		if !ok {
			continue
		}
		b, ok := o.localSource(c.Next, c.NextAction, c.Check)
		if !ok || b.step <= a.step || strings.Contains(user, c.Observation) || strings.Contains(user, c.Check) ||
			!c.linked(a, b) {
			continue
		}
		if c.Kind == "improved" && (b.failed || strings.Contains(a.text, c.Check) || strings.Contains(a.args, c.Check) || a.operation == b.operation) {
			continue
		}
		d := LocalDecision{Kind: c.Kind, Step: a.step, Next: b.step, Evidence: skill.Revision([]byte(a.hash + b.hash))}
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
			if out[i] != d {
				out[i].Kind = ""
			} // contradictory labels or attributions
		} else {
			out = append(out, d)
		}
	}
	return slices.DeleteFunc(out, func(d LocalDecision) bool { return d.Kind == "" })
}

var localIdentifier = regexp.MustCompile(`[\pL\pN_][\pL\pN_./:-]*`)

func (c localClaim) linked(a, b stepObservation) bool {
	if c.Link == "" || ContainsSecret(c.Link) {
		return false
	}
	has := func(s string) bool {
		return slices.ContainsFunc(localIdentifier.FindAllString(s, -1), func(token string) bool { return strings.TrimRight(token, ".:/") == c.Link })
	}
	if !has(b.args) {
		return false
	}
	if utf8.RuneCountInString(c.Link) >= 6 {
		return has(a.args) || has(a.text)
	}
	// Short names require three independent locations, with full token
	// boundaries checked in the originals, not only in selected excerpts.
	return has(c.Action) && has(c.NextAction) && has(a.args) && has(a.text)
}

func (o ReviewOptions) localSource(step int, action, result string) (stepObservation, bool) {
	var found stepObservation
	for _, v := range o.observations {
		if step != 0 && step != v.step || v.tool == "read_artifact" || !decisionQuote(v.args, action) || !decisionQuote(v.text, result) ||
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
			lines = append(lines, fmt.Sprintf("incomplete · local %s step %d→%d", d.Kind, d.Step, d.Next))
		}
		all[localKey] = c
	})
	return strings.Join(lines, " · "), err
}

func (all counters) localReport(name string, timeline bool) []string {
	var lines []string
	improved, repeated := 0, 0
	for _, d := range all[localKey].Local {
		if name != "" && name != d.Skill {
			continue
		}
		if d.Kind == "improved" {
			improved++
		} else {
			repeated++
		}
		if timeline {
			method := "unattributed"
			if d.Skill != "" {
				method = fmt.Sprintf("%s@%s method %s", d.Skill, d.Version, d.Rule)
			}
			lines = append(lines, fmt.Sprintf("%s reviewed · incomplete · session %s · step %d→%d · local %s · %s", reviewTime(d.Reviewed), d.Session, d.Step, d.Next, d.Kind, method))
		}
	}
	if !timeline && improved+repeated > 0 {
		lines = append(lines, fmt.Sprintf("%s · incomplete turns · local improvements %d · repeated errors %d", cmp.Or(name, "workspace"), improved, repeated))
	}
	return lines
}
