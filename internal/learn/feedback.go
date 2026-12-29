package learn

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/panzhenyu12/pagent/internal/skill"
)

// Feedback is private to a workspace. Restoring identical bytes restores their
// counters. No transcript or user feedback text here.
type Feedback struct {
	dir     string
	catalog *skill.Catalog
}

type TurnCost struct {
	Steps, Calls, Tokens, CacheRead, Timeouts int
}

type PathCounts struct {
	Matched, InAnswer, Followup int
}

func (p PathCounts) String() string {
	return fmt.Sprintf("method matches %d · result overlaps %d · later user clues %d", p.Matched, p.InAnswer, p.Followup)
}

type CitationCounts struct {
	CitedActions       int `json:"cited_actions,omitempty"`
	UnmatchedCitations int `json:"unmatched_citations,omitempty"`
}

func (c CitationCounts) summary(turns int) string {
	if turns > 0 && c.CitedActions == 0 {
		return fmt.Sprintf("adopted turns %d · action count unavailable for legacy turns", turns)
	}
	return fmt.Sprintf("adopted turns %d · explicitly cited actions %d · unmatched citations %d", turns, c.CitedActions, c.UnmatchedCitations)
}

type Day struct {
	CitationCounts
	Paths PathCounts  `json:"paths,omitzero"`
	Trace TraceCounts `json:"trace,omitzero"`
	TurnCost
	Turns, Suggested, Read, Adopted, Passed, Failed, Reminders int
	StepsToRead, StepsToAdopt                                  int
	Helpful, Misleading, Outdated, Irrelevant                  int
}

type Counts struct {
	Local       []LocalDecision    `json:"local,omitempty"`
	Decisions   []decision         `json:"decisions,omitempty"`
	Corrections []methodCorrection `json:"corrections,omitempty"`
	CitationCounts
	Paths   PathCounts              `json:"paths,omitzero"`
	Methods map[string]MethodCounts `json:"methods,omitempty"`

	Trace      TraceCounts    `json:"trace,omitzero"`
	Assessed   []string       `json:"assessed,omitempty"`
	LastEffect *Effect        `json:"last_effect,omitempty"`
	Rated      []string       `json:"rated,omitempty"`
	Days       map[string]Day `json:"days"`
	// Bounded hashed query features, learned only after positive user feedback.
	Cues                                                    [][]string `json:"cues,omitempty"`
	Suggested, Requested, Read, Partial, Revisited, Adopted int
	Passed, Failed, StaleCheck, Reminders                   int
	Helpful, Misleading, Outdated, Irrelevant               int
}

type counters map[string]Counts

func NewFeedback(root, workspace string, catalog *skill.Catalog) (*Feedback, error) {
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	return &Feedback{dir: filepath.Join(root, ".feedback", skill.Revision([]byte(real))), catalog: catalog}, nil
}

func (f *Feedback) load() (counters, error) {
	raw, err := readLocal(filepath.Join(f.dir, "usage.json"))
	if err != nil {
		return nil, err
	}
	all := counters{}
	if raw != "" {
		if json.Unmarshal([]byte(raw), &all) != nil || all == nil {
			return nil, fmt.Errorf("invalid skill feedback; no update")
		}
	}
	return all, nil
}

func (f *Feedback) update(change func(counters)) error {
	if err := os.MkdirAll(f.dir, 0700); err != nil {
		return err
	}
	d, err := os.OpenFile(f.dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer d.Close()
	if err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	all, err := f.load()
	if err != nil {
		return err
	}
	change(all)
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return replaceLocal(filepath.Join(f.dir, "usage.json"), string(data)+"\n")
}

func key(u skill.Use) string { return u.Name + "@" + u.Version }
func (f *Feedback) Record(uses []skill.Use, cost TurnCost) error {
	return f.Observe(uses, cost, nil, skill.Use{})
}

func (f *Feedback) Observe(uses []skill.Use, cost TurnCost, paths []MethodPath, clue skill.Use) error {
	today := time.Now().UTC().Format(time.DateOnly)
	if len(uses) == 0 && !clue.Read {
		return nil
	}
	return f.update(func(all counters) {
		if clue.Read {
			k := key(clue)
			if c, ok := all[k]; ok && c.Read > 0 && c.Days != nil {
				d := c.Days[today]
				c.Paths.Followup++
				d.Paths.Followup++
				c.Days[today] = d
				all[k] = c
			}
		}
		for _, u := range uses {
			if !validSlugRe.MatchString(u.Name) || u.Version == "" {
				continue
			}
			c := all[key(u)]
			if c.Days == nil {
				c.Days = map[string]Day{}
			}
			d := c.Days[today]
			if !u.Reminder {
				d.Turns++
				d.Steps += cost.Steps
				d.Calls += cost.Calls
				d.Timeouts += cost.Timeouts
				d.Tokens += cost.Tokens
				d.CacheRead += cost.CacheRead
			}
			d.StepsToRead += u.ReadStep
			d.StepsToAdopt += u.AdoptStep
			if u.Suggested {
				d.Suggested++
				c.Suggested++
			}
			if u.Requested {
				c.Requested++
			}
			if u.Read {
				d.Read++
				c.Read++
				for _, p := range paths {
					if p.Name == u.Name && p.Version == u.Version {
						d.Paths.Matched++
						c.Paths.Matched++
						if p.InAnswer {
							d.Paths.InAnswer++
							c.Paths.InAnswer++
						}
					}
				}
				if !u.Complete {
					c.Partial++
				}
			}
			if u.Revisited {
				c.Revisited++
			}
			c.CitedActions += u.CitedActions
			c.UnmatchedCitations += u.UnmatchedCitations
			d.CitedActions += u.CitedActions
			d.UnmatchedCitations += u.UnmatchedCitations
			if u.Adopted {
				d.Adopted++
				c.Adopted++
			}
			if u.Reminder {
				d.Reminders++
				c.Reminders++
			}
			switch u.Check {
			case "passed":
				d.Passed++
				c.Passed++
			case "failed":
				d.Failed++
				c.Failed++
			case "stale":
				c.StaleCheck++
			}
			c.Days[today] = d
			all[key(u)] = c
		}
	})
}

func currentRevision(s skill.Skill) string {
	if s.Scope == "builtin" {
		return skill.Revision([]byte(skill.Guide))
	}
	raw, err := readLocal(s.AbsPath)
	if err != nil || raw == "" {
		return ""
	}
	return skill.Revision([]byte(raw))
}

func (f *Feedback) cue(query string) []string {
	if secretRe.MatchString(query) {
		return nil
	}
	var tokens []string
	features := featureVector(query)
	// Keep a second signal for short CJK paraphrases without word boundaries.
	for _, r := range query {
		if unicode.Is(unicode.Han, r) {
			features["r:"+string(r)] = 1
		}
	}
	for token := range features {
		tokens = append(tokens, skill.Revision([]byte(f.dir+"\x00"+token)))
	}
	sort.Strings(tokens)
	return tokens[:min(len(tokens), 64)]
}

func cueMatch(query, known []string) bool {
	common := 0
	for _, tok := range query {
		if slices.Contains(known, tok) {
			common++
		}
	}
	size := max(len(query), len(known))
	return common >= 3 && common*2 >= size || common >= 8 && common*3 >= size
}

func (f *Feedback) Vote(u skill.Use, verdict, query string) error {
	return f.VoteOnce(u, verdict, query, "")
}

// VoteOnce guards against voting again on a restored session, under the
// same lock as the counters. Only store bounded hashes, never the query.
func (f *Feedback) VoteOnce(u skill.Use, verdict, query, digest string) error {
	s, ok := f.catalog.Get(u.Name)
	if !ok || u.Version == "" || u.Version != currentRevision(s) {
		return fmt.Errorf("no matching use of the current revision")
	}
	if !u.Read && !(u.Suggested && verdict == "irrelevant") {
		return fmt.Errorf("this skill was not read")
	}
	switch verdict {
	case "helpful", "misleading", "stale", "irrelevant":
	default:
		return fmt.Errorf("expected helpful, misleading, stale or irrelevant")
	}
	duplicate := false
	err := f.update(func(all counters) {
		c := all[key(u)]
		if digest != "" {
			if slices.Contains(c.Rated, digest) {
				duplicate = true
				return
			}
			c.Rated = append(c.Rated, digest)
			c.Rated = c.Rated[max(0, len(c.Rated)-128):]
		}
		today := time.Now().UTC().Format(time.DateOnly)
		if c.Days == nil {
			c.Days = map[string]Day{}
		}
		d := c.Days[today]
		switch verdict {
		case "helpful":
			d.Helpful++
			c.Helpful++
			if cue := f.cue(query); len(cue) >= 3 && !slices.ContainsFunc(c.Cues, func(old []string) bool { return slices.Equal(cue, old) }) {
				c.Cues = append(c.Cues, cue)
				c.Cues = c.Cues[max(0, len(c.Cues)-4):]
			}
		case "misleading":
			d.Misleading++
			c.Misleading++
		case "stale":
			d.Outdated++
			c.Outdated++
		case "irrelevant":
			d.Irrelevant++
			c.Irrelevant++
		}
		c.Days[today] = d
		all[key(u)] = c
	})
	if duplicate {
		return fmt.Errorf("turn already rated")
	}
	return err
}

func (c Counts) Status() string {
	switch {
	case c.Misleading+c.Outdated > 0 && c.Helpful > 0:
		return "mixed feedback"
	case c.Misleading > 0:
		return "reported misleading"
	case c.Outdated > 0:
		return "reported stale"
	case c.Helpful > 0:
		return "user confirmed helpful"
	case c.Failed > 0:
		return "command failed, usefulness unknown"
	case c.Passed > 0:
		return "command exited successfully, usefulness unknown"
	case c.Irrelevant > 0:
		return "weak match"
	}
	return "unverified"
}

func (f *Feedback) Report(name string) (string, error) {
	all, err := f.load()
	if err != nil {
		return "", err
	}
	local := all.localReport(name, false)
	var keys []string
	for k := range all {
		if k == localKey {
			continue
		}
		n, _, _ := strings.Cut(k, "@")
		if name == "" || name == n {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 && len(local) == 0 {
		if _, ok := f.catalog.Get(name); ok {
			return "Visible in current Skill index · no recorded suggestions or reads in this workspace.", nil
		}
		return "No skill observations in this workspace.", nil
	}
	sort.Strings(keys)
	methods := all.methods()
	tracked := map[string]bool{}
	for _, key := range keys {
		n, _, _ := strings.Cut(key, "@")
		for _, d := range all[key].Decisions {
			tracked[n+"/"+d.Rule] = true
		}
		for _, change := range all[key].Corrections {
			tracked[n+"/"+change.After] = true
		}
	}
	var lines []string
	for _, k := range keys {
		n, rev, _ := strings.Cut(k, "@")
		mark := ""
		var states []string
		if s, ok := f.catalog.Get(n); ok && rev == currentRevision(s) {
			mark = " · current"
			raw, _ := readLocal(s.AbsPath)
			for i, line := range strings.Split(raw, "\n") {
				h := skill.Revision([]byte(line))
				state := methods[n+"/"+h].summary()
				if tracked[n+"/"+h] {
					state = strings.TrimSpace(h + " " + state)
				}
				if state != "" {
					states = append(states, fmt.Sprintf("L%d %s", i+1, state))
				}
			}
		}
		c := all[k]
		lines = append(lines, fmt.Sprintf("%s%s · %s\nsuggested %d · requested %d · read %d (partial %d, revisited %d) · %s · cited commands passed %d / failed %d / stale %d · reminders %d\nhelpful %d · misleading %d · outdated %d · irrelevant %d", k, mark, c.Status(), c.Suggested, c.Requested, c.Read, c.Partial, c.Revisited, c.summary(c.Adopted), c.Passed, c.Failed, c.StaleCheck, c.Reminders, c.Helpful, c.Misleading, c.Outdated, c.Irrelevant))
		if len(states) > 0 {
			lines = append(lines, "unchanged methods across revisions · "+strings.Join(states, " · "))
		}
		if c.Paths != (PathCounts{}) {
			lines = append(lines, c.Paths.String())
		}
		if c.Trace.Total() > 0 {
			lines = append(lines, c.Trace.String())
			if c.LastEffect != nil {
				lines = append(lines, "latest "+c.LastEffect.String())
			}
		}
	}
	lines = append(lines, all.progress(name, false)...)
	lines = append(lines, local...)
	return strings.Join(lines, "\n"), nil
}

func (f *Feedback) Timeline(name string) (string, error) {
	all, err := f.load()
	if err != nil {
		return "", err
	}
	var lines []string
	avg := func(sum, n int) string {
		if n == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f", float64(sum)/float64(n))
	}
	for k, c := range all {
		n, _, _ := strings.Cut(k, "@")
		if name != "" && n != name {
			continue
		}
		for day, d := range c.Days {
			lines = append(lines, fmt.Sprintf("%s %s · turns %d · suggested %d · read %d · %s · avg first read/action step %s/%s · pass/fail %d/%d · reminders %d · helpful/misleading/stale/irrelevant %d/%d/%d/%d · timeouts %d · avg turn steps/calls/tokens/cached %s/%s/%s/%s", day, k, d.Turns, d.Suggested, d.Read, d.summary(d.Adopted), avg(d.StepsToRead, d.Read), avg(d.StepsToAdopt, d.Adopted), d.Passed, d.Failed, d.Reminders, d.Helpful, d.Misleading, d.Outdated, d.Irrelevant, d.Timeouts, avg(d.Steps, d.Turns), avg(d.Calls, d.Turns), avg(d.Tokens, d.Turns), avg(d.CacheRead, d.Turns)))
			if d.Paths != (PathCounts{}) {
				lines[len(lines)-1] += " · " + d.Paths.String()
			}
			if d.Trace.Total() > 0 {
				lines[len(lines)-1] += " · " + d.Trace.String()
			}
		}
	}
	lines = append(lines, all.progress(name, true)...)
	lines = append(lines, all.localReport(name, true)...)
	if len(lines) == 0 {
		return "No skill observations in this workspace.", nil
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}

// Long descriptions can bury a short but distinctive symptom in the cosine
// denominator. Require several shared features for the coverage fallback.
func metadataScore(query, meta string) float64 {
	base := textCosineSimilarity(query, meta)
	q, m := featureVector(query), featureVector(meta)
	matches := 0
	for w := range q {
		if m[w] > 0 {
			matches++
		}
	}
	if matches >= 2 && matches*8 >= len(q) {
		return max(base, 0.12+0.4*float64(matches)/float64(len(q)))
	}
	return base
}

// A verdict adjusts ranking only for already relevant candidates. A check
// alone cannot promote a skill; even a failure can be a useful diagnostic.
func (f *Feedback) Recall(query string) []skill.Suggestion {
	all, _ := f.load()
	type ranked struct {
		hit   skill.Suggestion
		score float64
	}
	var hits []ranked
	cue := f.cue(query)
	confirmed := map[string]bool{}
	for k, c := range all {
		if c.Misleading+c.Outdated+c.Irrelevant == 0 && slices.ContainsFunc(c.Cues, func(old []string) bool { return cueMatch(cue, old) }) {
			n, _, _ := strings.Cut(k, "@")
			confirmed[n] = true
		}
	}
	for _, s := range f.catalog.List() {
		if !validSlugRe.MatchString(s.Name) {
			continue
		}
		score := metadataScore(query, s.Name+" "+s.Description+" "+s.Topic)
		explicit := strings.Contains(strings.ToLower(query), s.Name)
		if !explicit && !confirmed[s.Name] && score < existingMatchMinSim {
			continue
		}
		v := currentRevision(s)
		if v == "" {
			continue
		}
		c := all[s.Name+"@"+v]
		if confirmed[s.Name] && slices.ContainsFunc(c.Cues, func(old []string) bool { return cueMatch(cue, old) }) {
			score = max(score, 0.6)
		}
		advice := ""
		if c.Outdated+c.Misleading > 0 {
			score *= 0.25
			advice = "(prior negative feedback; verify independently before use)"
		} else {
			if c.Helpful > 0 {
				score *= 1.3
			}
			if c.Irrelevant > 0 {
				score *= 0.5
			}
		}
		// A machine assessment is weaker than an explicit vote. Keep it
		// scoped to this revision and already relevant suggestions.
		if c.Helpful+c.Outdated+c.Misleading+c.Irrelevant == 0 {
			if c.Trace.Stale+c.Trace.Misleading > 0 {
				advice = "(prior concern; verify only if material and unresolved)"
				if c.Trace.Stale+c.Trace.Misleading >= 2 {
					score *= 0.85
				}
			} else if c.Trace.Helpful >= 2 {
				score *= 1.1
			}
		}
		if explicit {
			score += 2
		}
		if score >= existingMatchMinSim {
			hits = append(hits, ranked{skill.Suggestion{Name: s.Name, Version: v, Advice: advice}, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	var out []skill.Suggestion
	for _, h := range hits[:min(len(hits), 2)] {
		out = append(out, h.hit)
	}
	return out
}

type TraceCounts struct {
	PriorRead                                                   int `json:"prior_read,omitempty"`
	Helpful, Stale, Misleading, Unknown, Abstained, Unsupported int
}

func (t TraceCounts) Total() int {
	return t.Helpful + t.Stale + t.Misleading + t.Unknown + t.Abstained + t.Unsupported
}

func (t TraceCounts) String() string {
	return fmt.Sprintf("trace matched %d (prior read %d) · inferred helpful %d / stale %d / misleading %d / unknown %d · unmatched abstained %d / unsupported %d", t.Total()-t.Abstained-t.Unsupported, t.PriorRead, t.Helpful, t.Stale, t.Misleading, t.Unknown, t.Abstained, t.Unsupported)
}

func (t *TraceCounts) add(verdict string) {
	switch verdict {
	case "helpful":
		t.Helpful++
	case "stale":
		t.Stale++
	case "misleading":
		t.Misleading++
	case "unknown":
		t.Unknown++
	case "abstained":
		t.Abstained++
	case "unsupported":
		t.Unsupported++
	}
}

func (e Effect) String() string {
	state := e.Verdict
	if e.Reason != "" {
		state += " · " + e.Reason
	}
	if e.Step == 0 {
		return fmt.Sprintf("trace %s@%s · unmatched (%s)", e.Name, e.Version, state)
	}
	line := fmt.Sprintf("trace %s@%s step %d", e.Name, e.Version, e.Step)
	if e.PriorRead {
		line += " · prior read"
	}
	if e.Recovery > 0 {
		line += fmt.Sprintf(" → %d", e.Recovery)
	}
	if e.decision != nil {
		state += fmt.Sprintf(" · decision %d→%d %s", e.Step, e.decision.Next, e.decision.Impact)
	}
	return line + " · inferred " + state
}

// RecordEffects is independent of votes and curation. A retry or a manual
// review of the same observation cannot reinforce a previous inference.
func (f *Feedback) RecordEffects(turn string, effects []Effect, reviewed ...MethodPath) (string, error) {
	return f.RecordReview("", Review{Digest: turn}, effects, reviewed...)
}

func (r Review) observationID() string {
	if r.Turn.Digest != "" {
		return r.Turn.Digest
	}
	return r.Digest
}

// ReviewHistory reuses the method-history read. A repeated /learn can still
// produce new edits, but replaying an assessed turn needn't request effects.
func (f *Feedback) ReviewHistory(r Review) (MethodHistory, bool) {
	all, _ := f.load()
	id := skill.Revision([]byte(r.observationID()))
	for _, c := range all {
		if slices.Contains(c.Assessed, id) {
			return all.methods(), true
		}
	}
	return all.methods(), false
}

func (f *Feedback) RecordReview(session string, r Review, effects []Effect, reviewed ...MethodPath) (string, error) {
	turn := r.observationID()
	if len(effects) == 0 && len(reviewed) == 0 || turn == "" {
		return "", nil
	}
	today := time.Now().UTC().Format(time.DateOnly)
	var lines []string
	id := skill.Revision([]byte(turn))
	err := f.update(func(all counters) {
		// Consume only pre-existing counterexamples observed in a completed review.
		// A fresh negative assessment below can open a new recheck.
		var tested []string
		for _, p := range reviewed {
			k := p.Name + "@" + p.Version
			if slices.Contains(all[k].Assessed, id) {
				continue
			}
			if p.outcome != "" {
				if all.recordTest(p) {
					tested = append(tested, k)
					lines = append(lines, fmt.Sprintf("later observation %s %s step %d", p.outcome, k, p.Step))
				}
				continue
			}
			for k, c := range all {
				if !strings.HasPrefix(k, p.Name+"@") {
					continue
				}
				if m, ok := c.Methods[p.Hash]; ok {
					m.Reviewed = m.Stale + m.Misleading
					c.Methods[p.Hash] = m
				}
			}
		}
		seen := map[string]bool{}
		// Keep one conservative verdict per Skill per turn for existing ranking.
		// Different methods in the same turn have independent histories.
		overall := map[string]Effect{}
		for _, e := range effects {
			k := e.Name + "@" + e.Version
			prior, ok := overall[k]
			if !ok {
				overall[k] = e
			} else if prior.Verdict != e.Verdict {
				overall[k] = Effect{Name: e.Name, Version: e.Version, Verdict: "unknown", Step: prior.Step}
			}
		}
		for _, e := range effects {
			k := e.Name + "@" + e.Version
			c, ok := all[k]
			if !ok || c.Read == 0 || (!seen[k] && slices.Contains(c.Assessed, id)) || seen[k+"/"+e.RuleHash] {
				continue
			}
			if c.Days == nil {
				c.Days = map[string]Day{}
			}
			d := c.Days[today]
			if !seen[k] {
				primary := overall[k]
				if primary.PriorRead {
					c.Trace.PriorRead++
					d.Trace.PriorRead++
				}
				c.Trace.add(primary.Verdict)
				d.Trace.add(primary.Verdict)
				c.LastEffect = &primary
				c.Assessed = append(c.Assessed, id)
			}
			seen[k], seen[k+"/"+e.RuleHash] = true, true
			if e.decision != nil && session != "" && r.Turn.StartedAt > 0 && r.Turn.Digest != "" {
				d := *e.decision
				d.Rule, d.Session, d.Turn = e.RuleHash, skill.Revision([]byte(session)), id
				d.At, d.Tokens, d.ReviewTokens = r.Turn.StartedAt, r.Turn.TaskTokens, r.Usage.TotalTokens()
				c.Decisions = append(c.Decisions, d)
			}
			if e.RuleHash != "" && e.Verdict != "unknown" {
				if c.Methods == nil {
					c.Methods = map[string]MethodCounts{}
				}
				m := c.Methods[e.RuleHash]
				switch e.Verdict {
				case "helpful":
					m.Helpful++
				case "misleading":
					m.Misleading++
				case "stale":
					m.Stale++
				}
				c.Methods[e.RuleHash] = m
			}
			c.Days[today] = d
			all[k] = c
			lines = append(lines, e.String())
		}
		// A later result can test a previous decision without this turn
		// containing an attributable action of its own.
		for _, k := range tested {
			c := all[k]
			if !slices.Contains(c.Assessed, id) {
				c.Assessed = append(c.Assessed, id)
				all[k] = c
			}
		}
	})
	return strings.Join(lines, " · "), err
}
