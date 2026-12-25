package learn

import (
	"fmt"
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

func TracePaths(turn []provider.Message, tools ...provider.ToolSpec) []MethodPath {
	if len(turn) == 0 {
		return nil
	}
	cs, _ := turnCandidates(turn, tools...)
	return methodPaths(cs, false)
}

func methodPaths(cs []assessment, indexedOnly bool) []MethodPath {
	var paths []MethodPath
	byMethod := map[string]int{}
	for _, c := range cs {
		if c.method == "" || indexedOnly && !c.indexed || (c.action.Failed && transient.MatchString(c.action.Result)) {
			continue
		}
		hash := skill.Revision([]byte(c.method))
		p := MethodPath{Name: c.skill.Name, Version: c.skill.Version, Hash: hash, Step: c.action.Step, InAnswer: !c.action.Failed && len(c.findings) > 0}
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
	Reviewed                   int `json:"reviewed,omitempty"`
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
			x.Reviewed += v.Reviewed
			out[id] = x
		}
	}
	return out
}

func (m MethodCounts) summary() string {
	if m.Helpful+m.Stale+m.Misleading == 0 {
		return ""
	}
	return fmt.Sprintf("helpful %d · stale %d · misleading %d", m.Helpful, m.Stale, m.Misleading)
}

func (h MethodHistory) summary(name, line string) string {
	return h[name+"/"+skill.Revision([]byte(line))].summary()
}

// Only a previous adverse assessment plus a new observation can request
// an early recheck. A lexical match by itself is never negative feedback.
func (h MethodHistory) Recheck(paths []MethodPath) string {
	for _, p := range paths {
		m := h[p.Name+"/"+p.Hash]
		if m.Stale+m.Misleading > m.Reviewed {
			return p.Name
		}
	}
	return ""
}

// Method guidance is generated after computing the original revision. Keep
// the source lines available verbatim for correction and version checks.
func (h MethodHistory) annotate(name, body string) string {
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
		if counts := h.summary(name, line); counts != "" {
			lines[i] = "# Evidence: prior assessments · " + counts + "\n" + line
		}

	}
	return strings.Join(lines, "\n")
}

// Guide appends historical counts without changing the stored text or its hash.
func (f *Feedback) Guide(name, body string) string {
	return f.Methods().annotate(name, body)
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
