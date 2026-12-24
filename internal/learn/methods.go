package learn

import (
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// MethodPath is observable overlap, not a vote or an inference of causality.
// Only the strongest occurrence of a line is retained per turn.
type MethodPath struct {
	Name, Version, Hash string
	Step                int
	InAnswer            bool
}

func TracePaths(turn []provider.Message) []MethodPath {
	if len(turn) == 0 {
		return nil
	}
	cs, _ := turnCandidates(turn)
	var paths []MethodPath
	byMethod := map[string]int{}
	for _, c := range cs {
		if c.method == "" || (failedAction(c.action) && transient.MatchString(c.action.Result)) {
			continue
		}
		hash := skill.Revision([]byte(c.method))
		p := MethodPath{Name: c.skill.Name, Version: c.skill.Version, Hash: hash, Step: c.action.Step, InAnswer: !failedAction(c.action) && len(c.findings) > 0}
		id := key(c.skill) + "/" + hash
		if i, ok := byMethod[id]; ok {
			if p.InAnswer && !paths[i].InAnswer {
				paths[i] = p
			}
			continue
		}
		byMethod[id] = len(paths)
		paths = append(paths, p)
	}
	return paths
}

type MethodCounts struct {
	Helpful, Stale, Misleading int
}

// Attribute only to unchanged text in this workspace and Skill. A different
// wording starts without priors. Mere action overlap never affects selection.
type MethodHistory map[string]MethodCounts

func (f *Feedback) Methods() MethodHistory {
	all, _ := f.load()
	return all.methods()
}

func (all counters) methods() MethodHistory {
	out := MethodHistory{}
	for k, c := range all {
		name, _, _ := strings.Cut(k, "@")
		for h, v := range c.Methods {
			id := name + "/" + h
			x := out[id]
			x.Helpful += v.Helpful
			x.Stale += v.Stale
			x.Misleading += v.Misleading
			out[id] = x
		}
	}
	return out
}

func (c MethodCounts) state() string {
	bad := c.Stale + c.Misleading
	switch {
	case bad > 0 && c.Helpful > 0:
		return "mixed"
	case bad >= 2:
		return "suspend"
	case bad > 0:
		return "verify"
	case c.Helpful >= 2:
		return "prefer"
	}
	return ""
}

func (h MethodHistory) state(name, line string) string {
	return h[name+"/"+skill.Revision([]byte(line))].state()
}

// Only a previous adverse assessment plus a new observation can request
// an early recheck. A lexical match by itself is never negative feedback.
func (h MethodHistory) Recheck(paths []MethodPath) string {
	for _, p := range paths {
		switch h[p.Name+"/"+p.Hash].state() {
		case "verify", "suspend", "mixed":
			return p.Name
		}
	}
	return ""
}

// Method guidance is generated after computing the original revision. Keep
// the source lines available verbatim for correction and version checks.
func (h MethodHistory) annotate(name, body string, learning bool) string {
	if len(h) == 0 {
		return body
	}
	lines := strings.Split(body, "\n")
	fence := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		var note string
		switch h.state(name, line) {
		case "prefer":
			note = "Repeatedly supported. Preserve this method where applicable."
		case "mixed":
			note = "Conflicting outcomes. Check conditions and counterexamples before reuse."
		case "verify":
			note = "Prior counterexample. Verify independently before reuse."
		case "suspend":
			note = "Repeated counterexamples. Do not rely on this method. Check a replacement."
			if learning {
				note += " Prioritize correction or retirement only with fresh independent evidence."
			}
		default:
			continue
		}
		lines[i] = "# Evidence: " + note + "\n" + line
	}
	return strings.Join(lines, "\n")
}

// Apply the local policy without changing the stored Skill or its hash.
func (f *Feedback) Guide(name, body string) string {
	return f.Methods().annotate(name, body, false)
}

// NewClue is an observable follow-up, not a judgment about user intent.
// The previous answer lacked a literal the user then supplied and a later
// tool used. Never classify silence as a successful outcome.
func NewClue(previous string, turn []provider.Message) bool {
	if previous == "" || len(turn) == 0 || ContainsSecret(turn[0].Content) {
		return false
	}
	cues := literals(turn[0].Content)
	for _, m := range turn {
		for _, c := range m.ToolCalls {
			args := argumentText(string(c.Arguments))
			for _, w := range cues {
				if !strings.Contains(previous, w) && strings.Contains(args, w) {
					return true
				}
			}
		}
	}
	return false
}
