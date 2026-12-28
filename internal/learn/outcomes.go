package learn

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const maxOutcomeTests = 4

type methodTest struct {
	assessment
	later []stepObservation
}

// Identity includes the operation and its scope. Two different objects can
// report the same status. An annotation is not part of the operation.
func observationHash(tool, args, result string) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &obj) == nil {
		delete(obj, "skill_use")
		raw, _ := json.Marshal(obj)
		args = string(raw)
	}
	return skill.Revision([]byte(tool + "\x00" + args + "\x00" + result))
}

// Index fresh results by arguments so the model can select a linked method
// by number. A shared identifier only establishes a candidate for review.
func (opts ReviewOptions) outcomeTests(history []provider.Message, current []assessment, existing []skill.Skill, tools []provider.ToolSpec) ([]methodTest, string) {
	start := opts.turnStart(history)
	byScope := map[string][]stepObservation{}
	for _, o := range opts.observations {
		if o.index <= start || o.tool == "read_artifact" || ContainsSecret(o.text) || ContainsSecret(o.args) {
			continue
		}
		for _, id := range literals(o.args) {
			byScope[id] = append(byScope[id], o)
		}
	}
	if len(byScope) == 0 {
		return nil, ""
	}
	var tests []methodTest
	var b strings.Builder
	seen := map[string]bool{}
	add := func(cs []assessment, when string) {
		for _, c := range cs {
			if len(tests) == maxOutcomeTests {
				break
			}
			if c.method == "" {
				continue
			}
			key := c.skill.Name + "/" + skill.Revision([]byte(c.method))
			for _, id := range literals(argumentText(c.action.Arguments) + " " + c.action.Result) {
				if len(byScope[id]) == 0 || seen[key+"/"+id] {
					continue
				}
				var later []stepObservation
				for _, o := range byScope[id] {
					if o.index > c.action.ResultIndex && !slices.Contains(opts.Methods[key].Recent, o.hash) {
						later = append(later, o)
					}
				}
				if len(later) == 0 {
					continue
				}
				s, ok := findSkillByName(existing, c.skill.Name)
				if !ok || currentRevision(s) != c.skill.Version {
					break
				}
				seen[key+"/"+id] = true
				tests = append(tests, methodTest{c, later})
				fmt.Fprintf(&b, "\nT%d %s %s step=%d shared=%q %q", len(tests), c.skill.Name, when, c.action.Step, id, truncateRunes(c.method, 100))
				break
			}
		}
	}
	add(current, "current")
	// Hooks can precede the user message and obscure the preceding answer.
	end := start
	for end > 0 && opts.Synthetic[end-1] {
		end--
	}
	if end > 0 && len(tests) < maxOutcomeTests {
		prior, _ := traceCandidates(history[:end], opts.Synthetic, existing, tools...)
		add(prior, "previous")
	}
	if len(tests) == 0 {
		return nil, ""
	}
	return tests, `
Also return top-level "outcomes":[] by default. For each T, identify an actual prediction in the original rule. Would the same observation be expected if that claim were false? If yes or unclear, OMIT. Shared objects, procedural compliance, anecdotes and success after changing conditions are not tests. For a discriminating observation only: {"test":1,"claim":"exact predictive phrase in T","quote":"exact later result","verdict":"supports|challenges"}. Both excerpts 6+ characters. Result must come from a later call for the same identifier in the last turn. Preserve sound steps. Correct only what is disproved.` + b.String() + "\n"
}

type outcomeClaim struct {
	Test                  int
	Verdict, Claim, Quote string
}

func (opts ReviewOptions) outcomes(h []provider.Message, tests []methodTest, raw json.RawMessage) []MethodPath {
	var items []json.RawMessage
	if len(tests) == 0 || len(raw) == 0 || json.Unmarshal(raw, &items) != nil {
		return nil
	}
	byID := map[int]outcomeClaim{}
	for _, item := range items {
		var c outcomeClaim
		if json.Unmarshal(item, &c) != nil {
			continue
		}
		if _, duplicate := byID[c.Test]; duplicate {
			c.Verdict = ""
		}
		byID[c.Test] = c
	}
	start := opts.turnStart(h)
	var paths []MethodPath
	for i, test := range tests {
		claim := byID[i+1]
		if claim.Verdict != "supports" && claim.Verdict != "challenges" {
			continue
		}
		part, q := strings.TrimSpace(claim.Claim), strings.TrimSpace(claim.Quote)
		if utf8.RuneCountInString(part) < 6 || !strings.Contains(test.method, part) ||
			utf8.RuneCountInString(q) < 6 || len(q) > 256 || strings.ContainsAny(q, "\r\n") || ContainsSecret(q) ||
			strings.Contains(h[start].Content, q) || strings.Contains(test.question, q) || strings.Contains(test.action.Result, q) || strings.Contains(test.action.Arguments, q) || test.action.Saw(test.skill, q) {
			continue
		}
		for _, o := range test.later {
			if strings.Contains(o.text, q) && !strings.Contains(o.args, q) {
				paths = append(paths, MethodPath{Name: test.skill.Name, Version: test.skill.Version, Hash: skill.Revision([]byte(test.method)), Step: test.action.Step, outcome: claim.Verdict, resultHash: o.hash})
				break
			}
		}
	}
	return paths
}

// Deduplicate repeated reads of the same result even if the reviewer picks
// another excerpt. Keep only a small recent window per unchanged method.
func (all counters) recordTest(p MethodPath) bool {
	key := p.Name + "@" + p.Version
	c := all[key]
	if c.Read == 0 {
		return false
	}
	for k, v := range all {
		if strings.HasPrefix(k, p.Name+"@") && slices.Contains(v.Methods[p.Hash].Recent, p.resultHash) {
			return false
		}
	}
	if c.Methods == nil {
		c.Methods = map[string]MethodCounts{}
	}
	m := c.Methods[p.Hash]
	if p.outcome == "supports" {
		m.Supports++
	} else {
		m.Challenges++
	}
	m.Recent = append(m.Recent, p.resultHash)
	m.Recent = m.Recent[max(0, len(m.Recent)-8):]
	c.Methods[p.Hash] = m
	all[key] = c
	return true
}
