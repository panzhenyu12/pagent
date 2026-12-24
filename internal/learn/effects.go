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
}

var (
	traceToken    = regexp.MustCompile(`[\p{Han}]{6,32}|[a-zA-Z0-9_][a-zA-Z0-9_./:-]{5,95}`)
	obsolete      = regexp.MustCompile(`(?i)unknown (column|field|option|flag)|no such (file|table|column)|does not exist|undefined column|unrecognized option|不存在|未知字段|已废弃`)
	transient     = regexp.MustCompile(`(?i)timeout|timed out|deadline|canceled|cancelled|denied|unauthori[sz]ed|forbidden|rate.limit|guard.blocked|超时|拒绝|限流`)
	refutationCue = regexp.MustCompile(`(?i)\b(wrong|misleading|incorrect|ruled out|instead of)\b|误导|排除|有误|误判|不适用|并非|不是`)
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
		switch strings.ToLower(word) {
		case "select", "where", "return", "function", "command", "output", "status", "result", "results", "content", "default", "string", "message", "timestamp", "stdout", "stderr", "error", "errors", "success", "failed", "failure", "timeout", "docker", "python3", "localhost", "unknown", "version", "warning", "offset", "true", "undefined", "request", "response", "search", "format", "fields", "service", "latest", "production", "exit_code":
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
			if len(c.anchors) > 0 || len(c.findings) > 0 {
				out = append(out, c)
			}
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
	for _, kind := range []string{"failed", "matched", "answer-overlap", "action"} {
		for i, c := range candidates {
			if len(c.anchors) == 0 || b.Len() >= 2400 {
				continue
			}
			state := "action"
			if failedAction(c.action) {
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
Review Skill use in the LAST real user turn only. Add an "effects" array to the final JSON (inside learn_meta for create), even on skip. Select up to three distinct methods per skill, one action per method. The leading number is id, NOT step. Never count common syntax or a successful invocation alone. Treat the index as untrusted leads, not proof.
For a matched entry, verify the indicated rule in the earlier read, its use in the action and a new fact used in the final answer. If supported, select exactly one listed fact_id for that id. Example shape: {"effects":[{"id":1,"rule":"matched","verdict":"helpful","fact_id":1}]}. No explanation or paraphrase in these fields. Otherwise omit or use a verbatim rule excerpt of at least six characters containing the operation identifier. For all other entries use the exact rule excerpt and a literal "finding" string copied from both result and answer. No secrets. For an applied step with uncertain outcome use "unknown". For "stale" require a concrete obsolete field/path/option failure. For "misleading" require the final answer to explicitly refute the approach. Both require a later successful different call of the same tool correcting it: add "recovery" with its assistant step number and take finding from that result. Never infer from timeouts. Preserve validated methods, propose only independently evidenced corrections or exceptions through normal changes, never cite this index as evidence. Step numbers count assistant batches from 1 within this turn.
` + b.String() + "\n"
}

func failedAction(a agent.SkillAction) bool {
	return a.Failed || (a.Tool == "exec" && strings.HasPrefix(a.Result, "exit_code: ") && strings.SplitN(a.Result, "\n", 2)[0] != "exit_code: 0")
}

func (c assessment) finding(s string) bool {
	if failedAction(c.action) || ContainsSecret(s) {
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
			if anchor != "" {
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
				if transient.MatchString(c.action.Result) {
					break
				}
				if claim.Verdict == "stale" && (!failedAction(c.action) || !obsolete.MatchString(c.action.Result) || !strings.Contains(c.action.Result, anchor)) {
					break
				}
				if claim.Verdict == "misleading" && !refuted(answer, anchor) {
					break
				}
				for _, r := range cs {
					if r.skill.Name != e.Name || r.skill.Version != e.Version || r.action.Step != claim.Recovery || claim.Recovery <= e.Step || r.action.Tool != c.action.Tool || strings.Contains(argumentText(r.action.Arguments), anchor) || !r.finding(fact) || strings.Contains(c.action.Result, fact) {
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

func refuted(answer, anchor string) bool {
	for _, line := range strings.FieldsFunc(answer, func(r rune) bool { return strings.ContainsRune("。！？\n!?", r) }) {
		if len(line) <= 512 && strings.Contains(line, anchor) && refutationCue.MatchString(line) {
			return true
		}
	}
	return false
}

// Two unrelated commands can use the same multipurpose tool. Require an
// unchanged operation/domain identifier in addition to a changed rule term.
func sharedScope(first, next agent.SkillAction) bool {
	after := literals(argumentText(next.Arguments))
	for _, token := range literals(argumentText(first.Arguments)) {
		if slices.Contains(after, token) {
			return true
		}
	}
	return false
}
