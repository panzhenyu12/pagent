package agent

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

type RecallSkills func(string) []skill.Suggestion

func supportsCitation(name string) bool {
	switch name {
	case "exec", "read_file", "write_file", "rg_search":
		return true
	}
	return strings.HasPrefix(name, "mcp__")
}

// Never overwrite a field owned by a tool. Keep unrelated schema constraints
// as raw JSON so large numeric defaults survive this presentation-only change.
func citationSchema(raw json.RawMessage) (map[string]json.RawMessage, map[string]json.RawMessage) {
	var schema, fields map[string]json.RawMessage
	if json.Unmarshal(raw, &schema) != nil || schema == nil {
		return nil, nil
	}
	if props := schema["properties"]; props != nil {
		if json.Unmarshal(props, &fields) != nil || fields == nil || fields["skill_use"] != nil {
			return nil, nil
		}
	} else {
		if string(schema["type"]) != `"object"` {
			return nil, nil
		}
		fields = map[string]json.RawMessage{}
	}
	return schema, fields
}

func (s *Session) nativeCitationField(name string) bool {
	if !strings.HasPrefix(name, "mcp__") {
		return false
	}
	def, ok := s.registry.Get(name)
	if !ok {
		return false
	}
	return citationField(def.InputSchema) != nil
}

func citationField(raw json.RawMessage) json.RawMessage {
	var schema struct{ Properties map[string]json.RawMessage }
	_ = json.Unmarshal(raw, &schema)
	return schema.Properties["skill_use"]
}

// No extra model step or extra tool is needed.
// Keep citations in canonical history but strip them before approval/dispatch.
const citationSpec = `{"type":"string","description":"Applied step only: skill-name|exact quote (6+ chars, no secrets)."}`

func (s *Session) toolSpecs() []provider.ToolSpec {
	specs := s.registry.Specs()
	if s.recall == nil {
		return specs
	}
	for i, spec := range specs {
		if !supportsCitation(spec.Name) {
			continue
		}
		schema, fields := citationSchema(spec.InputSchema)
		if schema == nil {
			continue
		}
		fields["skill_use"] = json.RawMessage(citationSpec)
		schema["properties"], _ = json.Marshal(fields)
		specs[i].InputSchema, _ = json.Marshal(schema)
	}
	return specs
}

func withoutCitation(name string, raw json.RawMessage) json.RawMessage {
	if !supportsCitation(name) {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj["skill_use"] == nil {
		return raw
	}
	delete(obj, "skill_use")
	stripped, _ := json.Marshal(obj)
	return stripped
}

func (s *Session) suggest(query, source string, shown *[]skill.Suggestion) error {
	if s.recall == nil || len(*shown) >= 2 {
		return nil
	}
	var hints []string
	for _, hit := range s.recall(query) {
		duplicate := false
		for _, prior := range *shown {
			if prior.Name == hit.Name {
				duplicate = true
			}
		}
		if duplicate {
			continue
		}
		hit.Source = source
		*shown = append(*shown, hit)
		hints = append(hints, hit.Name+" "+hit.Advice)
		if len(*shown) >= 2 {
			break
		}
	}
	if len(hints) == 0 {
		return nil
	}
	note := "Possible skills: " + strings.Join(hints, ", ") + ". Read relevant steps via read_skill, check applicability and cite applied steps in skill_use. Current evidence takes precedence."
	return s.appendTaggedMessage(provider.NewUserMessage(note), messageTag{origin: OriginHook, originSubtype: SubtypeSkillRecall})
}

var (
	skillTruncation = regexp.MustCompile(`^\[output truncated: total (\d+) lines, \d+ bytes \| saved as artifact_id="([^"]+)"\]`)
	skillRevision   = regexp.MustCompile(`^# Revision: ([a-f0-9]{16})(?:\n|$)`)
)

// SkillArtifactID identifies follow-up pages belonging to a clipped read_skill.
func SkillArtifactID(content string) string {
	if m := skillTruncation.FindStringSubmatch(content); m != nil {
		return m[2]
	}
	return ""
}

type reading struct {
	use      skill.Use
	visible  []string
	coverage pages
	checks   map[string]string
}

// Count only visible lines. On a byte-capped preview either boundary line may
// be incomplete; don't count it toward coverage until it has been re-read.
func (r *reading) read(content string) string {
	r.use.Read = true
	r.visible = append(r.visible, content)
	if !strings.HasPrefix(content, "[output truncated") {
		r.use.Complete = true
		return ""
	}
	r.use.Truncated = true
	m := skillTruncation.FindStringSubmatch(content)
	if m == nil {
		return ""
	}
	r.coverage.total, _ = strconv.Atoi(m[1])
	_, preview, ok := strings.Cut(content, "--- HEAD PREVIEW ---\n")
	head, tail, split := strings.Cut(preview, "\n\n--- TAIL PREVIEW ---\n")
	if ok && split {
		n := r.coverage.total
		r.coverage.spans = append(r.coverage.spans, lineRange{1, strings.Count(head, "\n")}, lineRange{n - strings.Count(tail, "\n") + 1, n})
	}
	return m[2]
}

func (r *reading) page(id, content string) {
	header, body, _ := strings.Cut(content, "\n")
	m := pageHeader.FindStringSubmatch(header)
	if m == nil || m[1] != "artifact" || m[2] != id {
		return
	}
	first, _ := strconv.Atoi(m[3])
	last, _ := strconv.Atoi(m[4])
	total, _ := strconv.Atoi(m[5])
	if total != r.coverage.total || first < 1 || first > last || last > total {
		return
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if strings.HasPrefix(lines[len(lines)-1], "[note: output capped") {
		lines = lines[:len(lines)-1]
		if len(lines) > 0 && strings.HasSuffix(lines[len(lines)-1], "[line truncated]") {
			lines = lines[:len(lines)-1]
		}
		if len(lines) == 0 || len(lines) > last-first+1 {
			return
		}
		last = first + len(lines) - 1
	}
	if len(lines) != last-first+1 {
		return
	}
	var visible []string
	for i, line := range lines {
		txt, ok := strings.CutPrefix(line, strconv.Itoa(first+i)+": ")
		if !ok {
			return
		}
		visible = append(visible, txt)
	}
	r.visible = append(r.visible, visible...)
	r.use.Revisited = true
	r.coverage.spans = append(r.coverage.spans, lineRange{first, last})
	r.use.Complete = r.use.Complete || r.coverage.covers(1)
}

func (r *reading) cites(step string) bool {
	step = strings.TrimSpace(step)
	if utf8.RuneCountInString(step) < 6 || strings.ContainsAny(step, "\r\n") {
		return false
	}
	for line := range r.lines {
		if strings.Contains(line, step) {
			return true
		}
	}
	return false
}

func (r *reading) citation(quote string) *reading {
	if r == nil || !r.use.Read {
		return nil
	}
	if !r.cites(quote) {
		r.use.UnmatchedCitations++
		return nil
	}
	r.use.CitedActions++
	return r
}

func (r *reading) lines(yield func(string) bool) {
	for _, part := range r.visible {
		for line := range strings.SplitSeq(part, "\n") {
			if strings.HasPrefix(line, "# Case") || strings.HasPrefix(line, "# When applying") || strings.HasPrefix(line, "# Source:") || strings.HasPrefix(line, "# Skill:") || strings.HasPrefix(line, "# Revision:") || strings.HasPrefix(line, "# Evidence:") || strings.HasPrefix(line, "[output truncated") || strings.HasPrefix(line, "Use read_artifact") {
				continue
			}
			if !yield(line) {
				return
			}
		}
	}
}

// MethodLine identifies an unambiguous visible line. Repeated page reads
// do not break identity. A tie across different lines gives no attribution.
func (a SkillAction) MethodLine(u skill.Use, terms []string, minimum int) string {
	r := a.visible[u.Name]
	if !a.AfterRead(u) || len(terms) < minimum {
		return ""
	}
	best, chosen, tie := minimum-1, "", false
	for line := range r.lines {
		hits := 0
		for _, k := range terms {
			if strings.Contains(line, k) {
				hits++
			}
		}
		if hits > best {
			best, chosen, tie = hits, line, false
		} else if hits == best && line != chosen {
			tie = true
		}
	}
	if chosen == "" || tie {
		return ""
	}
	return chosen
}

// skillActivity is shared by live turns and offline trace analysis. Only
// earlier, successfully delivered results can support an action, never a
// skill fetched in the same parallel batch.
func skillActivity(msgs []provider.Message, shown []skill.Suggestion) []skill.Use {
	return collectSkillActivity(msgs, shown, nil)
}

func collectSkillActivity(msgs []provider.Message, shown []skill.Suggestion, native func(string) bool) []skill.Use {
	return scanSkillActivity(msgs, shown, native, nil)
}

// SkillTrail contains private, in-memory evidence only. Each action sees the
// same Skill pages the model had before that parallel batch, never later ones.
type SkillTrail struct {
	start     int
	keepPrior func(skill.Use) bool
	Reads     []skill.Use
	Actions   []SkillAction
}

type SkillAction struct {
	ResultIndex             int // position in the original transcript, shared by parallel siblings
	Step                    int
	Tool, Arguments, Result string
	Failed                  bool
	visible                 map[string]reading
	citedName, citedLine    string
}

// CitedMethod is resolved against the pages delivered before this call.
// A citation identifies the method only. It cannot establish its effect.
func (a SkillAction) CitedMethod(use skill.Use) string {
	if a.citedName == use.Name && a.AfterRead(use) {
		return a.citedLine
	}
	return ""
}

func (a SkillAction) PriorRead(u skill.Use) bool {
	return a.AfterRead(u) && a.visible[u.Name].use.ReadStep == 0
}

func (a SkillAction) AfterRead(use skill.Use) bool {
	r, ok := a.visible[use.Name]
	return ok && r.use.Version == use.Version
}

func (a SkillAction) Saw(use skill.Use, quote string) bool {
	r, ok := a.visible[use.Name]
	return ok && r.use.Version == use.Version && r.cites(quote)
}

func TraceSkills(turn []provider.Message, tools ...provider.ToolSpec) SkillTrail {
	return TraceSkillsSince(turn, 0, nil, tools...)
}

// TraceSkillsSince carries only visible, versioned pages from the same
// request prefix. Actions, outcomes and step numbers start at the new turn.
func TraceSkillsSince(turn []provider.Message, start int, keep func(skill.Use) bool, tools ...provider.ToolSpec) SkillTrail {
	// MCP servers can own a field with the same name. Use the original
	// request schemas to distinguish it from the agent's annotation.
	native := map[string]bool{}
	for _, spec := range tools {
		if strings.HasPrefix(spec.Name, "mcp__") {
			field := citationField(spec.InputSchema)
			native[spec.Name] = field != nil && string(field) != citationSpec
		}
	}
	trail := SkillTrail{start: start, keepPrior: keep}
	for _, u := range scanSkillActivity(turn, nil, func(name string) bool { return native[name] }, &trail) {
		if u.Read && u.Version != "" {
			trail.Reads = append(trail.Reads, u)
		}
	}
	return trail
}

func scanSkillActivity(msgs []provider.Message, shown []skill.Suggestion, native func(string) bool, trail *SkillTrail) []skill.Use {
	byName := map[string]*reading{}
	artifacts := map[string]*reading{}
	lookup := func(name string) *reading {
		if byName[name] == nil {
			byName[name] = &reading{use: skill.Use{Name: name}}
		}
		return byName[name]
	}
	for _, s := range shown {
		r := lookup(s.Name)
		r.use.Suggested = true
		r.use.SuggestionSource = s.Source
		r.use.Version = s.Version
	}
	stepNo := 0
	var calls map[string]provider.ToolCall
	for i, m := range msgs {
		prior := trail != nil && i < trail.start
		if trail != nil && i == trail.start && i > 0 {
			calls = nil
			for name, r := range byName {
				if !r.use.Read || trail.keepPrior == nil || !trail.keepPrior(r.use) {
					delete(byName, name)
				}
			}
		}
		if m.Role == provider.RoleAssistant {
			if !prior {
				stepNo++
			}
			calls = map[string]provider.ToolCall{}
			for _, c := range m.ToolCalls {
				if _, exists := calls[c.ID]; exists || c.ID == "" {
					calls[c.ID] = provider.ToolCall{}
					continue
				}
				calls[c.ID] = c
			}
			continue
		}
		if m.Role != provider.RoleTool {
			continue
		}
		type args struct {
			Name, Command, Workdir string
			Artifact               string `json:"artifact_id"`
			Citation               string `json:"skill_use"`
		}
		type paired struct {
			a     args
			r     provider.ToolResult
			cited *reading
		}
		seen := map[string]bool{}
		for _, res := range m.ToolResults {
			if seen[res.CallID] {
				delete(calls, res.CallID)
			}
			seen[res.CallID] = true
		}
		var batch []paired
		edited := false
		for _, res := range m.ToolResults {
			if prior && res.ToolName != "read_skill" && res.ToolName != "read_artifact" {
				continue
			}
			c, ok := calls[res.CallID]
			if !ok || c.Name != res.ToolName {
				continue
			}
			delete(calls, res.CallID)
			var a args
			if strings.HasPrefix(c.Name, "mcp__") {
				// Other MCP fields may have arbitrary types, including name/command.
				if native != nil && native(c.Name) {
					continue
				}
				var extra struct {
					Citation string `json:"skill_use"`
				}
				if json.Unmarshal(c.Arguments, &extra) != nil {
					continue
				}
				a.Citation = extra.Citation
			} else if json.Unmarshal(c.Arguments, &a) != nil {
				continue
			}
			var cited *reading
			if supportsCitation(c.Name) && len(byName) != 0 {
				name, quote, _ := strings.Cut(a.Citation, "|")
				body, status := tool.Observe(res)
				if status == tool.Unknown {
					continue
				}
				cited = byName[strings.TrimSpace(name)].citation(quote)
				if trail != nil {
					action := SkillAction{Step: stepNo, ResultIndex: i, Tool: c.Name, Arguments: string(withoutCitation(c.Name, c.Arguments)), Result: body, Failed: status == tool.Failed, visible: make(map[string]reading)}
					// Snapshot the slice headers. Visible text is append-only.
					for name, r := range byName {
						if r.use.Read && r.use.Version != "" {
							action.visible[name] = reading{use: r.use, visible: r.visible}
						}
					}
					if cited != nil {
						action.citedName = cited.use.Name
						action.citedLine = action.MethodLine(cited.use, []string{strings.TrimSpace(quote)}, 1)
					}
					trail.Actions = append(trail.Actions, action)
				}
			}
			batch = append(batch, paired{a, res, cited})
			if res.ToolName == "write_file" && !res.IsError {
				edited = true
			}
		}
		if edited {
			for _, r := range byName {
				for cmd, check := range r.checks {
					if check == "passed" {
						r.checks[cmd] = "stale"
					}
				}
			}
		}
		// An uncited rerun can update an earlier cited check only when the
		// command and working directory match. Parallel failures take priority.
		failed := map[string]bool{}
		for _, pair := range batch {
			a, res := pair.a, pair.r
			if !supportsCitation(res.ToolName) {
				continue
			}
			cited := pair.cited
			if cited != nil && !res.IsError && !cited.use.Adopted {
				cited.use.AdoptStep = stepNo
				cited.use.Adopted = true
			}
			if res.ToolName != "exec" || strings.TrimSpace(a.Command) == "" {
				continue
			}
			workdir := a.Workdir
			if workdir == "" {
				workdir = "."
			}
			id := workdir + "\x00" + strings.TrimSpace(a.Command)
			_, outcome := tool.Observe(res)
			status := "unknown"
			if outcome == tool.Succeeded {
				status = "passed"
				if edited {
					status = "stale"
				}
			} else if outcome == tool.Failed {
				status = "failed"
			}
			if status == "failed" {
				failed[id] = true
			}
			if failed[id] {
				status = "failed"
			}
			for _, r := range byName {
				if r != cited && r.checks[id] == "" {
					continue
				}
				if r.checks == nil {
					r.checks = map[string]string{}
				}
				r.checks[id] = status
			}
		}
		for _, pair := range batch {
			a, res := pair.a, pair.r
			switch res.ToolName {
			case "read_skill":
				name := strings.TrimSpace(a.Name)
				if name == "" {
					continue
				}
				r := lookup(name)
				r.use.Requested = true
				if res.IsError || res.Content == "" {
					continue
				}
				header := res.Content
				if strings.HasPrefix(header, "[output truncated") {
					_, header, _ = strings.Cut(header, "--- HEAD PREVIEW ---\n")
				}
				if m := skillRevision.FindStringSubmatch(header); m != nil {
					if r.use.Version != "" && r.use.Version != m[1] {
						// Never credit the new revision with an older citation or page.
						r = &reading{use: skill.Use{Name: name, Requested: true}}
						byName[name] = r
					}
					r.use.Version = m[1]
				} else if trail != nil {
					continue // never attribute an unversioned page to a previous read
				}
				if r.use.ReadStep == 0 {
					r.use.ReadStep = stepNo
				}
				if id := r.read(res.Content); id != "" {
					artifacts[id] = r
				}
			case "read_artifact":
				if r := artifacts[a.Artifact]; r != nil && !res.IsError {
					r.page(a.Artifact, res.Content)
				}
			}
		}
	}
	var out []skill.Use
	for _, r := range byName {
		severity := map[string]int{"passed": 1, "stale": 2, "unknown": 3, "failed": 4}
		for _, state := range r.checks {
			if severity[state] > severity[r.use.Check] {
				r.use.Check = state
			}
		}
		out = append(out, r.use)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var pageHeader = regexp.MustCompile(`^\[(file|artifact) (.+) \| lines (\d+)-(\d+) of (\d+)\]$`)

type lineRange struct{ first, last int }

type pages struct {
	total int
	spans []lineRange
}

func (p *pages) covers(start int) bool {
	if p == nil {
		return false
	}
	slices.SortFunc(p.spans, func(a, b lineRange) int { return a.first - b.first })
	for _, span := range p.spans {
		if span.first > start {
			return false
		}
		start = max(start, span.last+1)
	}
	return start > p.total
}
