package learn

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const casePrompt = `
Keep the primary Skill concise: methods, checks, conditions and counterexamples. Prefer improving existing sections over appending incident narratives. If a concrete example helps distinguish when to change a decision, include it in the proposal. Otherwise omit it. Shape:
"example":{"title":"short distinct label","clue":"when to recall","turn":"wrong assumption and the observation that changed direction","check":"how to verify independently","except":"when this analogy breaks","quote":"6+ characters copied from this turn's successful tool output","replace":"exact prior title only if improving or superseding it"}
When only the example is new, prefer merge with empty changes over a new Skill. Prefer contrasting decisions over repeats. Omit routine successes, identifiers, private logs, secrets and speculative outcomes. Keep each field brief. Omit the replace key unless actually replacing a listed case. At most %d active cases, never evict by age. An old example is not fresh evidence.
`

// Cases belong to a Skill revision. Only the lookup cues enter read_skill.
type Case struct {
	Intermediate bool   `json:"intermediate,omitempty"`
	Title        string `json:"title"`
	Clue         string `json:"clue"`
	Turn         string `json:"turn"`
	Check        string `json:"check"`
	Except       string `json:"except"`
	Quote        string `json:"quote,omitempty"`
	Replace      string `json:"replace,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
}

type maintenance struct {
	Derived   []Case       `json:",omitempty"`
	Retire    []string     `json:",omitempty"`
	Edit      *Case        `json:",omitempty"`
	Cases     []Case       `json:",omitempty"`
	Limit     int          `json:",omitempty"`
	Organized string       `json:",omitempty"`
	Notes     []ChangeNote `json:",omitempty"`
}

func (j journal) activeCases(markdown string) []Case {
	v := j.Versions
	if len(v) > 0 && markdown != "" && v[len(v)-1].Content.Markdown == markdown {
		return v[len(v)-1].Content.Cases
	}
	return nil
}

func caseIndex(cases []Case) string {
	if len(cases) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n# Case clues (historical hypotheses only):\n")
	for _, c := range cases {
		label := ""
		if c.Intermediate {
			label = " (intermediate, task unfinished)"
		}
		fmt.Fprintf(&b, "# Case · %s · %s%s\n", c.Title, c.Clue, label)
	}
	return b.String()
}

// Updates are explicit. A full library is not a FIFO.
func upsert(cases []Case, c Case, limit int) ([]Case, bool) {
	i := -1
	for n, old := range cases {
		if c.Replace == old.Title {
			i = n
		}
		if strings.EqualFold(c.Title, old.Title) && c.Replace != old.Title {
			return cases, false
		}
		if old.Clue == c.Clue && old.Check == c.Check && old.Turn == c.Turn && old.Except == c.Except {
			return cases, false
		}
	}
	if c.Replace != "" && i < 0 {
		return cases, false
	}
	c.Replace = ""
	out := slices.Clone(cases)
	if i >= 0 {
		out[i] = c
		return out, true
	}
	if len(out) >= limit {
		return cases, false
	}
	return append(out, c), true
}

func (c Case) complete() bool {
	for _, s := range []string{c.Title, c.Clue, c.Turn, c.Check, c.Except} {
		if strings.TrimSpace(s) == "" || strings.ContainsAny(s, "\r\n") || ContainsSecret(s) {
			return false
		}
	}
	return true
}

func (o ReviewOptions) casesEnabled() bool {
	return o.MaxCases > 0 && (!o.StepLimited || o.ReviewChanges)
}

func (p *Proposal) selectCase(current []Case, h []provider.Message, o ReviewOptions) {
	if p.Example == nil {
		return
	}
	c := *p.Example
	p.Example = nil
	if !o.casesEnabled() {
		return
	}
	c.Title = strings.TrimSpace(c.Title)
	c.Intermediate = o.StepLimited
	if !c.complete() || c.Intermediate && (c.Replace != "" || finalClaim.MatchString(strings.Join([]string{c.Title, c.Clue, c.Turn, c.Check, c.Except}, " "))) {
		p.Warnings = append(p.Warnings, "Omitted incomplete or sensitive case.")
		return
	}
	o.observations = stepObservations(h, o.turnStart(h))
	c.Evidence = o.stepEvidence(Change{Quote: c.Quote})
	c.Quote = ""
	if c.Evidence == "" {
		p.Warnings = append(p.Warnings, "Omitted case without matching current tool evidence.")
		return
	}
	next, ok := upsert(current, c, o.MaxCases)
	if !ok {
		p.Warnings = append(p.Warnings, "Case unchanged: duplicate, capacity reached or invalid replacement.")
		return
	}
	if c.Replace != "" {
		p.Warnings = append(p.Warnings, "Replaces case: "+c.Replace)
	}
	p.memory.Cases, p.memory.Limit, p.memory.Edit = next, o.MaxCases, &c
}

// Only a registered, active personal Skill can supply private examples.
func Cases(root string, s skill.Skill) []Case {
	if root == "" || !validSlugRe.MatchString(s.Name) {
		return nil
	}
	if sharedSource(root, s.Name, s.AbsPath) {
		root = SharedDir(root)
	}
	path, _ := filepath.Abs(filepath.Join(root, s.Name, "SKILL.md"))
	if path != s.AbsPath {
		return nil
	}
	store, err := openStore(root, "", s.Name, false)
	if err != nil {
		return nil
	}
	defer store.lock.Close()
	return store.current.Cases
}

func CaseHint(cases []Case) string {
	if len(cases) == 0 {
		return ""
	}
	return caseIndex(cases) + "# Case · use read_case(name,query) for a matching title or symptom only if needed. Recheck against current evidence.\n"
}

func RecallCase(cases []Case, query string) (string, error) {
	query = strings.TrimSpace(query)
	best, score := -1, 0.0
	for i, c := range cases {
		if strings.EqualFold(c.Title, query) {
			best = i
			break
		}
		if sim := textCosineSimilarity(query, c.Title+" "+c.Clue); sim > score {
			best, score = i, sim
		}
	}
	if best < 0 {
		return "", fmt.Errorf("no matching case")
	}
	c := cases[best]
	c.Evidence = ""
	data, _ := json.Marshal(c)
	return "Historical example only. Verify the check and exceptions against current evidence.\n" + string(data), nil
}

func (p *Proposal) SameDraft(other *Proposal) bool {
	return p.SkillName == other.SkillName && p.Body() == other.Body() && slices.Equal(p.memory.Cases, other.memory.Cases) && slices.Equal(p.memory.Retire, other.memory.Retire) && slices.Equal(p.memory.Derived, other.memory.Derived)
}

// Each incoming turn proposes at most one case against the installed
// revision. Apply it to the pending collection instead of replacing it.
func (p *Proposal) joinMemory(in *Proposal) bool {
	if p.memory.Organized != "" || in.memory.Organized != "" {
		p.memory.Organized, p.memory.Notes, p.memory.Retire, p.memory.Derived = "", nil, nil, nil
		p.Warnings = append(p.Warnings, "Combined edits changed the layout. Run /learn --organize after approval.")
	}
	if in.memory.Edit == nil {
		return false
	}
	next := in.memory.Cases
	if p.memory.Cases != nil {
		var ok bool
		next, ok = upsert(p.memory.Cases, *in.memory.Edit, in.memory.Limit)
		if !ok {
			p.Warnings = append(p.Warnings, "Kept earlier cases. Pending case duplicated, conflicted or exceeded capacity.")
			return false
		}
	}
	p.memory.Cases, p.memory.Limit = next, in.memory.Limit
	if p.memory.Edit == nil {
		p.memory.Edit = in.memory.Edit
	}
	return true
}

func (m maintenance) retained(previous []Case) []Case {
	if m.Cases != nil {
		previous = m.Cases
	}
	if len(m.Retire) > 0 {
		previous = slices.DeleteFunc(slices.Clone(previous), func(c Case) bool { return slices.Contains(m.Retire, c.Title) })
	}
	return append(previous[:len(previous):len(previous)], m.Derived...)
}

func (m *maintenance) dropDerived(title string) bool {
	i := slices.IndexFunc(m.Derived, func(c Case) bool { return c.Title == title })
	if i < 0 {
		return false
	}
	m.Derived = slices.Delete(m.Derived, i, i+1)
	m.Notes = slices.DeleteFunc(m.Notes, func(n ChangeNote) bool { return n.Kind == "historical case" && n.Scope == title })
	return true
}
