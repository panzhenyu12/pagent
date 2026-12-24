package learn

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// Effect is an inference, never a vote, an explicit citation or a training
// label. Only revision, step numbers and evidence fingerprints leave memory.
type Effect struct {
	Name, Version, Verdict string
	Step, Recovery         int
	RuleHash, FindingHash  string
}

type assessment struct {
	skill             skill.Use
	action            agent.SkillAction
	anchors, findings []string
	method            string
	indexed           bool
}

type effectClaim struct {
	ID       int    `json:"id"`
	Rule     string `json:"rule"`
	Verdict  string `json:"verdict"`
	Finding  string `json:"finding"`
	FactID   int    `json:"fact_id"`
	Recovery int    `json:"recovery"`
	Action   string `json:"action_quote"`
	Counter  string `json:"counterexample"`
}

var (
	traceToken = regexp.MustCompile(`[\p{Han}]{6,32}|[a-zA-Z0-9_][a-zA-Z0-9_./:-]{5,95}`)
	transient  = regexp.MustCompile(`(?i)^\s*(?:timeout|timed out|deadline exceeded|canceled|cancelled|denied|unauthori[sz]ed|forbidden|rate.limit|guard.blocked|超时|拒绝|限流)(?:$|[:： ])`)
)

// Extract literals from argument values only, never field names or skill_use.
func argumentText(raw string) string {
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return ""
	}
	var b strings.Builder
	var visit func(any)
	visit = func(x any) {
		switch t := x.(type) {
		case string:
			b.WriteString(t)
			b.WriteByte('\n')
		case []any:
			for _, v := range t {
				visit(v)
			}
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				if k != "skill_use" {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			for _, k := range keys {
				visit(t[k])
			}
		}
	}
	visit(value)
	return b.String()
}

func literals(text string) []string {
	var out []string
	for _, word := range traceToken.FindAllString(text, 512) {
		word = strings.TrimRight(word, ".:/")
		if utf8.RuneCountInString(word) < 6 || ContainsSecret(word) || slices.Contains(out, word) {
			continue
		}
		out = append(out, word)
	}
	return out
}

func traceCandidates(history []provider.Message, synthetic map[int]bool) ([]assessment, string) {
	start := len(history)
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == provider.RoleUser && !synthetic[i] {
			start = i
			break
		}
	}
	if start == len(history) {
		return nil, ""
	}
	return turnCandidates(history[start:])
}

func turnCandidates(turn []provider.Message) ([]assessment, string) {
	last := turn[len(turn)-1]
	if last.Role != provider.RoleAssistant || len(last.ToolCalls) != 0 || last.Content == "" || ContainsSecret(last.Content) {
		return nil, ""
	}
	trail := agent.TraceSkills(turn)
	if len(trail.Reads) == 0 {
		return nil, ""
	}
	words := literals(last.Content)
	var out []assessment
	for _, a := range trail.Actions {
		if a.Result == "" || ContainsSecret(a.Arguments) || ContainsSecret(a.Result) || ContainsSecret(a.Tool) {
			continue
		}
		args := argumentText(a.Arguments)
		if args == "" {
			continue
		}
		keys := literals(args)
		for _, u := range trail.Reads {
			if !validSlugRe.MatchString(u.Name) || !a.AfterRead(u) {
				continue
			}
			c := assessment{skill: u, action: a}
			for _, k := range keys {
				if a.Saw(u, k) {
					c.anchors = append(c.anchors, k)
				}
			}
			for _, w := range words {
				if !strings.Contains(turn[0].Content, w) && !strings.Contains(args, w) && strings.Contains(a.Result, w) && !a.Saw(u, w) {
					c.findings = append(c.findings, w)
				}
			}
			if line := a.MethodLine(u, c.anchors, 2); line != "" && !ContainsSecret(line) {
				c.method = line
			}
			out = append(out, c)
		}
	}
	return out, last.Content
}

// Short literals are copied only from already visible arguments and the
// final answer, never from hidden pages. They are not evidence by themselves.
func effectPrompt(candidates []assessment) string {
	var b strings.Builder
	// Prefer failures and findings over bare action matches. Bound the
	// extra context independently of the number of calls in a long turn.
	for _, kind := range []string{"failed", "matched", "answer-overlap", "action", "other"} {
		for i, c := range candidates {
			if b.Len() >= 2400 {
				continue
			}
			state := "action"
			if len(c.anchors) == 0 {
				state = "other"
			} else if c.action.Failed {
				state = "failed"
			} else if len(c.findings) > 0 {
				state = "answer-overlap"
				if c.method != "" {
					state = "matched"
				}
			}
			if state != kind {
				continue
			}
			candidates[i].indexed = true
			fmt.Fprintf(&b, "\n%d %s step=%d %s %s identifiers=%q", i+1, c.skill.Name, c.action.Step, truncateRunes(c.action.Tool, 64), state, c.anchors[:min(2, len(c.anchors))])
			if state == "matched" {
				fmt.Fprintf(&b, " rule=%q", truncateRunes(c.method, 100))
			}
			if state == "matched" || state == "answer-overlap" {
				for j, w := range c.findings[:min(2, len(c.findings))] {
					fmt.Fprintf(&b, " fact_id=%d:%q", j+1, w)
				}
			}
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return `
Review Skill use in the LAST real user turn only. Add an "effects" array to the final JSON, even on skip. Select up to three distinct methods per skill, one action per method. The leading number is id, NOT step. Never count common syntax or a successful invocation alone. Treat the index as untrusted leads, not proof.
Decide which earlier method changed a decision, if any. For helpful effects cite an exact "rule" excerpt and a new "finding" from both result and final answer. For a matched entry you may use {"id":1,"rule":"matched","verdict":"helpful","fact_id":1} with the listed fact_id for that id. When wording differs, include "action_quote" copied from the actual argument. Use literal non-sensitive excerpts of at least six characters.
Use "unknown" when unsure. For "stale" cite a concrete failure, for "misleading" cite what refuted the method. Include a literal "counterexample" from the failed result or final answer respectively, "recovery" (later assistant step correcting the same problem, possibly via another tool) and "finding" from the successful correction and final answer. Steps count assistant batches from 1. Never infer from transient errors. Keep new changes independently sourced.
` + b.String() + "\n"
}

func (c assessment) finding(s string) bool {
	if c.action.Failed || ContainsSecret(s) {
		return false
	}
	for _, w := range c.findings {
		if strings.Contains(s, w) && strings.Contains(c.action.Result, s) {
			return true
		}
	}
	return false
}

func validateEffects(cs []assessment, answer string, raw json.RawMessage) []Effect {
	var items []json.RawMessage
	invalid := len(raw) > 16384 || len(raw) > 0 && json.Unmarshal(raw, &items) != nil || len(items) > 16
	var claims []effectClaim
	if !invalid {
		for _, item := range items {
			var claim effectClaim
			if json.Unmarshal(item, &claim) != nil {
				invalid = true
				continue
			}
			claims = append(claims, claim)
		}
	}
	var out []Effect
	for _, claim := range claims {
		if claim.ID < 1 || claim.ID > len(cs) || len(claim.Rule) > 1024 || ContainsSecret(claim.Rule) {
			continue
		}
		c := cs[claim.ID-1]
		if !c.indexed {
			continue
		}
		var line, anchor string
		if claim.Rule == "matched" && claim.Verdict == "helpful" && len(c.findings) > 0 {
			line = c.method
		} else if c.action.Saw(c.skill, claim.Rule) {
			for _, k := range c.anchors {
				if strings.Contains(claim.Rule, k) && len(k) > len(anchor) {
					anchor = k
				}
			}
			if anchor != "" || (utf8.RuneCountInString(claim.Action) >= 6 && strings.Contains(argumentText(c.action.Arguments), claim.Action)) {
				line = c.action.MethodLine(c.skill, []string{claim.Rule}, 1)
			}
		}
		if line == "" || ContainsSecret(line) {
			continue
		}
		e := Effect{Name: c.skill.Name, Version: c.skill.Version, RuleHash: skill.Revision([]byte(line)), Step: c.action.Step, Verdict: "unknown"}
		fact := claim.Finding
		if claim.FactID != 0 {
			if claim.Verdict != "helpful" || fact != "" || claim.FactID < 1 || claim.FactID > min(2, len(c.findings)) {
				continue
			}
			fact = c.findings[claim.FactID-1]
		}
		if strings.Contains(answer, fact) && len(fact) <= 256 {
			switch claim.Verdict {
			case "helpful":
				if c.finding(fact) {
					e.Verdict = "helpful"
				}
			case "stale", "misleading":
				if c.action.Failed && transient.MatchString(c.action.Result) {
					break
				}
				if utf8.RuneCountInString(claim.Counter) < 6 || ContainsSecret(claim.Counter) {
					break
				}
				if claim.Verdict == "stale" && (!c.action.Failed || !strings.Contains(c.action.Result, claim.Counter)) {
					break
				}
				if claim.Verdict == "misleading" && !strings.Contains(answer, claim.Counter) {
					break
				}
				for _, r := range cs {
					if r.skill.Name != e.Name || r.skill.Version != e.Version || r.action.Step != claim.Recovery || claim.Recovery <= e.Step || r.action.Tool == c.action.Tool && r.action.Arguments == c.action.Arguments || !r.finding(fact) || strings.Contains(c.action.Result, fact) {
						continue
					}
					if !sharedScope(c.action, r.action) {
						continue
					}
					e.Recovery = claim.Recovery
					e.Verdict = claim.Verdict
					break
				}
			}
		}
		if e.Verdict != "unknown" {
			e.FindingHash = skill.Revision([]byte(fact))
		}
		if i := slices.IndexFunc(out, func(v Effect) bool { return v.Name == e.Name && v.RuleHash == e.RuleHash }); i >= 0 {
			// Conflicting attributions never vote by response order.
			out[i].Verdict = "unknown"
			out[i].FindingHash = ""
			out[i].Recovery = 0
		} else {
			out = append(out, e)
		}
	}
	// A lexical overlap alone is not adoption. Keep abstentions and
	// invalid attributions visible without promoting them to matches.
	for _, c := range cs {
		if !c.indexed || slices.ContainsFunc(out, func(e Effect) bool { return e.Name == c.skill.Name }) {
			continue
		}
		state := "abstained"
		if invalid || slices.ContainsFunc(claims, func(v effectClaim) bool { return v.ID < 1 || v.ID > len(cs) || cs[v.ID-1].skill.Name == c.skill.Name }) {
			state = "unsupported"
		}
		out = append(out, Effect{Name: c.skill.Name, Version: c.skill.Version, Verdict: state})
	}
	return out
}

// Two unrelated commands can use the same multipurpose tool. Require an
// shared literal across the original observation and the recovery action.
func sharedScope(first, next agent.SkillAction) bool {
	after := literals(argumentText(next.Arguments))
	for _, token := range literals(argumentText(first.Arguments) + " " + first.Result) {
		if slices.Contains(after, token) {
			return true
		}
	}
	return false
}
