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
	decision               *decision
	revisit                string
	Name, Version, Verdict string
	Step, Recovery         int
	RuleHash, FindingHash  string
	PriorRead              bool   `json:"prior_read,omitempty"`
	Reason                 string `json:"reason,omitempty"`
}

type assessment struct {
	skill             skill.Use
	action            agent.SkillAction
	anchors, findings []string
	method            string
	indexed, cited    bool
	question          string
	turn              []provider.Message
}

type effectClaim struct {
	Decision json.RawMessage `json:"decision,omitempty"`
	Revisit  bool            `json:"revisit,omitempty"`
	ID       int             `json:"id"`
	Rule     string          `json:"rule"`
	Verdict  string          `json:"verdict"`
	Finding  string          `json:"finding"`
	FactID   int             `json:"fact_id"`
	Recovery int             `json:"recovery"`
	Action   string          `json:"action_quote"`
	Counter  string          `json:"counterexample"`
	Answer   string          `json:"answer_quote"`
	Next     int             `json:"next_step"`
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

func traceCandidates(history []provider.Message, synthetic map[int]bool, existing []skill.Skill, tools ...provider.ToolSpec) ([]assessment, string) {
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
	trail := visibleTrail(history, start, existing, tools)
	return assessments(history[start:], trail)
}

func visibleTrail(history []provider.Message, start int, existing []skill.Skill, tools []provider.ToolSpec) agent.SkillTrail {
	keep := func(u skill.Use) bool {
		s, ok := findSkillByName(existing, u.Name)
		return ok && u.Version != "" && u.Version == currentRevision(s)
	}
	return agent.TraceSkillsSince(history, start, keep, tools...)
}

func turnCandidates(turn []provider.Message, tools ...provider.ToolSpec) ([]assessment, string) {
	return assessments(turn, agent.TraceSkills(turn, tools...))
}

func assessments(turn []provider.Message, trail agent.SkillTrail) ([]assessment, string) {
	last := turn[len(turn)-1]
	if last.Role != provider.RoleAssistant || len(last.ToolCalls) != 0 || last.Content == "" || ContainsSecret(last.Content) {
		return nil, ""
	}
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
		keys := literals(args)
		for _, u := range trail.Reads {
			if !validSlugRe.MatchString(u.Name) || !a.AfterRead(u) {
				continue
			}
			line := a.CitedMethod(u)
			if args == "" && line == "" || ContainsSecret(line) {
				continue
			}
			c := assessment{skill: u, action: a, turn: turn, question: turn[0].Content, method: line, cited: line != ""}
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
			if line := a.MethodLine(u, c.anchors, 2); !c.cited && !ContainsSecret(line) {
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
	// Prioritize verified citations before inferred leads. Bound the
	// extra context independently of the number of calls in a long turn.
	for _, kind := range []string{"cited", "failed", "matched", "answer-overlap", "action", "other"} {
		for i, c := range candidates {
			if b.Len() >= 2400 {
				continue
			}
			state := "action"
			if c.cited {
				state = "cited"
			} else if len(c.anchors) == 0 {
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
			if c.action.PriorRead(c.skill) {
				b.WriteString(" prior_read")
			}
			if c.cited {
				fmt.Fprintf(&b, " failed=%t rule=%q use_rule=cited", c.action.Failed, truncateRunes(c.method, 100))
			} else if state == "matched" {
				fmt.Fprintf(&b, " rule=%q use_rule=matched", truncateRunes(c.method, 100))
			} else {
				b.WriteString(" use_rule=quote")
			}
			if state == "matched" || state == "answer-overlap" || c.cited && !c.action.Failed {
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
Review Skill use in the LAST real user turn. Return top-level "effects" even on skip. Decide which method changed a decision, including an avoided error. Treat index entries as untrusted leads. A read, citation or successful call alone proves no benefit. prior_read means the method was still in context. Only this turn's actions and outcomes count.
Return effects:[] if none apply. Select up to three distinct methods per Skill. Emit ONE effect per method. Put the follow-up in decision.next, never as another effect. Include consequential user-directed choices even if benefit is unknown. Use the leading id. For use_rule=quote, copy an exact excerpt from read_skill, e.g. {"id":number,"rule":"verbatim method excerpt","action_quote":"verbatim indexed argument value","verdict":"helpful|unknown|stale|misleading","finding":"verbatim result"}. For other entries use the indicated use_rule value as "rule". Omit unrelated methods even if the action succeeded. Use non-sensitive excerpts of 6+ characters.
For helpful give a listed fact_id or a new "finding" from both result and answer. With explicit attribution you may instead pair a new result "finding" with a corresponding "answer_quote" or with "next_step" and "action_quote" from the later decision.
Use unknown when unsure. For stale or misleading cite "counterexample" from the failed result or refuting answer respectively, "recovery" (later corrective step) and a new "finding" in both corrected result and answer. Steps count assistant batches from 1. Exclude transient errors. Keep lessons independently sourced.
` + decisionPrompt + b.String() + "\n"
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

// A cited method can change a later decision without its result being
// repeated verbatim. Check both sources and ordering, leaving relevance to
// the reviewer. A citation or an echoed argument alone proves nothing.
func (c assessment) decisionEvidence(claim effectClaim, cs []assessment, answer string) bool {
	fact := strings.TrimSpace(claim.Finding)
	if !c.cited || c.action.Failed || utf8.RuneCountInString(fact) < 6 || ContainsSecret(fact) ||
		!strings.Contains(c.action.Result, fact) || strings.Contains(c.question, fact) ||
		strings.Contains(c.action.Arguments, fact) || c.action.Saw(c.skill, fact) {
		return false
	}
	if claim.Next == 0 {
		return decisionQuote(answer, claim.Answer)
	}
	return claim.Next > c.action.Step && claim.Answer == "" && slices.ContainsFunc(cs, func(next assessment) bool {
		return next.action.Step == claim.Next && next.skill == c.skill && decisionQuote(argumentText(next.action.Arguments), claim.Action)
	})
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
	rejected := map[string]string{}
	for _, claim := range claims {
		if claim.ID < 1 || claim.ID > len(cs) {
			invalid = true
			continue
		}
		c := cs[claim.ID-1]
		if !c.indexed {
			rejected[c.skill.Name] = "action outside index"
			continue
		}
		if len(claim.Rule) > 1024 || ContainsSecret(claim.Rule) {
			rejected[c.skill.Name] = "invalid rule"
			continue
		}
		var line, anchor string
		if c.cited && claim.Rule == "cited" {
			line = c.method
		} else if !c.cited && !c.action.Failed && claim.Rule == "matched" && len(c.findings) > 0 {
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
			rejected[c.skill.Name] = "rule not linked to action"
			continue
		}
		e := Effect{Name: c.skill.Name, Version: c.skill.Version, PriorRead: c.action.PriorRead(c.skill), RuleHash: skill.Revision([]byte(line)), Step: c.action.Step, Verdict: "unknown"}
		fact := claim.Finding
		if claim.FactID != 0 {
			if claim.Verdict != "helpful" || fact != "" || claim.FactID < 1 || claim.FactID > min(2, len(c.findings)) {
				rejected[c.skill.Name] = "invalid fact reference"
				continue
			}
			fact = c.findings[claim.FactID-1]
		}
		if claim.Verdict == "helpful" && len(fact) <= 256 {
			if claim.Next != 0 || claim.Answer != "" {
				if claim.Rule == "cited" && claim.FactID == 0 && c.decisionEvidence(claim, cs, answer) {
					e.Verdict = "helpful"
				}
			} else if strings.Contains(answer, fact) && c.finding(fact) {
				e.Verdict = "helpful"
			}
		} else if strings.Contains(answer, fact) && len(fact) <= 256 {
			switch claim.Verdict {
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
		} else if claim.Verdict != "unknown" {
			e.Reason = "unverified outcome"
		}
		e.decision = checkDecision(c, cs, claim.Decision)
		if claim.Revisit && (e.Verdict == "stale" || e.Verdict == "misleading" || e.decision != nil && e.decision.Risk == "error") {
			e.revisit = line
		}
		if i := slices.IndexFunc(out, func(v Effect) bool { return v.Name == e.Name && v.RuleHash == e.RuleHash }); i >= 0 {
			// A separately reported follow-up isn't an independent vote.
			// Keep the single verified chain, never two competing decisions.
			prev := out[i]
			var chain *decision
			if prev.Reason != "duplicate assessment" {
				if prev.decision != nil && e.decision == nil && prev.decision.Next == e.Step {
					chain = prev.decision
				}
				if e.decision != nil && prev.decision == nil && e.decision.Next == prev.Step {
					chain = e.decision
					out[i] = e
				}
			}
			out[i].Verdict = "unknown"
			out[i].Reason = "duplicate assessment"
			out[i].FindingHash = ""
			out[i].Recovery = 0
			out[i].decision, out[i].revisit = chain, ""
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
		state, reason := "abstained", rejected[c.skill.Name]
		if invalid && reason == "" {
			reason = "invalid claim or action ID"
		}
		if reason != "" {
			state = "unsupported"
		}
		out = append(out, Effect{Name: c.skill.Name, Version: c.skill.Version, Verdict: state, Reason: reason})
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
