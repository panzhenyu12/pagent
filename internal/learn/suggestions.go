package learn

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/skill"
)

const suggestionPrompt = `
[Library review] Separately assess the relevant installed guides, even when task proposals are empty. Do they repeat a decision, give contradictory advice under the same conditions, or split one method across guides that always need to be read together? Check for distinct triggers, exceptions and prior feedback. Preserve useful boundaries. Prefer an existing guide for matching task lessons.
Include a top-level "suggestions" array (empty if nothing is supported). Each entry:
{"issue":"duplicate|conflict|fragmentation","action":"combine|revise|archive","target":"workspace-name","before":"current problem and conditions","after":"specific change, what stays and any unresolved risk","evidence":[{"name":"workspace-name","quote":"literal body excerpt"},{"name":"other-name","quote":"literal body excerpt"}]}
Use the user's language for before/after. Cite every involved existing_content including the workspace target. For conflict cite both positions. Quote distinctive literal text of at least six characters per source. Guide excerpts are evidence for suggestions only. Only suggest archive after reading the entire target and checking unique exceptions and cases. No changes are applied. Keep suggestions out of task proposals and task evidence. Omit if uncertain. No private identifiers or credentials.
`

const compareBeforeRouting = `
First check the catalog for other plausible guides covering the same decision as the task or an included guide. Only entries with <existing_content> have been read. If any relevant alternatives lack bodies, return {"inspect":["name-of-current-guide","other-name"]} alone to compare them BEFORE deciding, even when no new task lesson is needed. This one grouped lookup replaces the selection, so include all needed names. Do not request unrelated guides.
`

// Suggestion is an advisory comparison, never a patch or a task outcome.
// Only the program can bind a reference to a visible revision.
type Suggestion struct {
	Issue, Action, Target string
	Before, After         string
	Refs                  []GuideRef
	RecheckOf             string `json:"recheck,omitempty"`
}

type GuideRef struct {
	Name, Scope, Revision, Evidence string
}

func (s Suggestion) ID() string {
	identity := []any{s.Target, s.Issue, s.Action, s.Refs}
	if s.RecheckOf != "" {
		identity = append(identity, s.RecheckOf)
	}
	data, _ := json.Marshal(identity)
	return "@" + skill.Revision(data)[:10]
}

func (s Suggestion) Current(catalog []skill.Skill) bool {
	for _, ref := range s.Refs {
		g, ok := findSkillByName(catalog, ref.Name)
		if !ok || g.Scope != ref.Scope || currentRevision(g) != ref.Revision {
			return false
		}
	}
	return len(s.Refs) > 0
}

// Decode independently. A malformed suggestion cannot invalidate a lesson
// or another suggestion. Never persist the model's raw quotes or paths.
func checkSuggestions(raw json.RawMessage, loaded map[string]sourceStamp, catalog []skill.Skill) []Suggestion {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []Suggestion
items:
	for _, item := range items {
		var d struct {
			Issue, Action, Target, Before, After string
			Evidence                             []struct{ Name, Quote string }
		}
		if json.Unmarshal(item, &d) != nil || ContainsSecret(d.Before+" "+d.After) {
			continue
		}
		s := Suggestion{Issue: d.Issue, Action: d.Action, Target: d.Target, Before: singleLine(d.Before), After: singleLine(d.After)}
		if s.Before == "" || s.After == "" || !slices.Contains([]string{"duplicate", "conflict", "fragmentation"}, s.Issue) || !slices.Contains([]string{"combine", "revise", "archive"}, s.Action) {
			continue
		}
		target, ok := findSkillByName(catalog, s.Target)
		if !ok || target.Scope != "workspace" || s.Action == "archive" && loaded[s.Target].pages != nil {
			continue
		}
		for _, e := range d.Evidence {
			st, ok := loaded[e.Name]
			quote := strings.TrimSpace(e.Quote)
			if !ok || ContainsSecret(quote) || utf8.RuneCountInString(quote) < 6 || !strings.Contains(st.visible, quote) {
				continue items
			}
			g, _ := findSkillByName(catalog, e.Name)
			ref := GuideRef{e.Name, g.Scope, fmt.Sprintf("%x", st.skill[:8]), skill.Revision([]byte(quote))}
			if !slices.Contains(s.Refs, ref) {
				s.Refs = append(s.Refs, ref)
			}
		}
		if !slices.ContainsFunc(s.Refs, func(r GuideRef) bool { return r.Name == s.Target }) ||
			s.Action == "combine" && !slices.ContainsFunc(s.Refs, func(r GuideRef) bool { return r.Name != s.Target }) ||
			s.Issue == "conflict" && len(s.Refs) < 2 {
			continue
		}
		slices.SortFunc(s.Refs, func(a, b GuideRef) int { return strings.Compare(a.Name+" "+a.Evidence, b.Name+" "+b.Evidence) })
		if s.Current(catalog) {
			out = append(out, s)
		}
	}
	return out
}

// Suggestions outlive the task approval queue. Pin to this workspace and
// session, and drop superseded revisions on the next update.
func (f *ReviewFile) Suggestions(memory []Suggestion, catalog []skill.Skill, add []Suggestion, dismiss string) ([]Suggestion, error) {
	return f.updateSuggestions(memory, catalog, add, dismiss, nil)
}

// Only an approved merge may carry a diagnostic question to a new revision.
// Drop the obsolete evidence fingerprint. The next preview must read the
// current originals and substantiate every edit again.
func (f *ReviewFile) AfterMerge(memory []Suggestion, catalog []skill.Skill, applied *ApplyResult) ([]Suggestion, error) {
	return f.updateSuggestions(memory, catalog, nil, "", applied)
}

func (f *ReviewFile) updateSuggestions(memory []Suggestion, catalog []skill.Skill, add []Suggestion, dismiss string, applied *ApplyResult) ([]Suggestion, error) {
	all := slices.Clone(memory)
	write := len(add) > 0 || dismiss != "" || applied != nil
	var path string
	if f != nil {
		if err := f.checkDir(); err != nil {
			return nil, err
		}
		dir := filepath.Dir(f.path)
		if write {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
			lock, err := lockDirectory(dir, true)
			if err != nil {
				return nil, err
			}
			defer lock.Close()
		}
		path = f.path + ".suggestions"
		raw, err := readLocal(path)
		if err != nil {
			return nil, err
		}
		if raw != "" {
			if err = json.Unmarshal([]byte(raw), &all); err != nil {
				return nil, err
			}
		}
	}
	var out []Suggestion
	seen := map[string]bool{}
	for _, s := range append(slices.Clone(add), all...) {
		if applied != nil && applied.Revision != applied.PreviousRevision {
			s.Refs = slices.Clone(s.Refs)
			for i, ref := range s.Refs {
				g, ok := findSkillByName(catalog, ref.Name)
				if ok && g.AbsPath == applied.SkillPath && ref.Revision == applied.PreviousRevision {
					if s.RecheckOf == "" {
						s.RecheckOf = s.ID()
					}
					s.Refs[i].Revision = applied.Revision
					s.Refs[i].Evidence = ""
				}
			}
		}
		id := s.ID()
		if id != dismiss && !seen[id] && s.Current(catalog) {
			seen[id] = true
			out = append(out, s)
		}
	}
	if write && f != nil {
		data, _ := json.Marshal(out)
		if len(out) == 0 {
			data = nil
		}
		return out, replaceLocal(path, string(data))
	}
	return out, nil
}
