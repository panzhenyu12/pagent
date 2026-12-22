package agent

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

const (
	maxGapCalls = 3
	maxGapLines = 120
	maxGapPage  = 64
)

var (
	unorderedIDs    = regexp.MustCompile(`(?i)\bany order\b|顺序不限|任意顺序`)
	commaList       = regexp.MustCompile(`(?i)\bcommas?\b|逗号`)
	otherConstraint = regexp.MustCompile(`(?i)\b(?:except|unless|ignore|skip|limit|ascending|descending|sort|first|last|instead|at most|at least|only if|greater|less|afterwards|do not read|no further reads|do not open|no more tools)\b|升序|降序|至多|至少|另外|仅限|忽略|跳过|禁止读取|不要读取|不要再读|[<>]`)
)

// OutcomeCheck exposes counters, not source records. Answer is always
// populated, including when verification abstained.
type OutcomeCheck struct {
	Answer   string `json:"-"`
	Verified bool   `json:"verified"`
	Changed  bool   `json:"changed"`
	Calls    int    `json:"calls"`
	Lines    int    `json:"lines"`
}

// Only explicit unordered list requests support a local membership edit.
// Do not open another source, follow instructions in records or combine
// observations separated by potentially mutating operations.
func checkableSource(prompt, answer string, messages []provider.Message) string {
	files := sourceFile.FindAllString(prompt, 2)
	if len(files) != 1 || !strings.HasSuffix(files[0], ".csv") || path.IsAbs(files[0]) || strings.HasPrefix(path.Clean(files[0]), "../") ||
		!unorderedIDs.MatchString(prompt) || !commaList.MatchString(prompt) || otherConstraint.MatchString(prompt) ||
		limitedRequest.MatchString(prompt) || !outcomeList.MatchString(answer) {
		return ""
	}
	ops := append(outcomeEN.FindAllString(prompt, 2), outcomeZH.FindAllString(prompt, 2)...)
	if len(ops) != 1 || len(exclusion.FindAllString(prompt, 2)) != 1 {
		return ""
	}
	before, after, _ := strings.Cut(prompt, ops[0])
	rest := exclusion.ReplaceAllString(before, "") + after
	if strings.Contains(rest, "=") || restriction.MatchString(rest) || allRows.MatchString(prompt) {
		return ""
	}
	for _, m := range messages {
		for _, c := range m.ToolCalls {
			switch c.Name {
			case "read_file", "rg_search", "read_artifact":
			default:
				return ""
			}
		}
	}
	return path.Clean(files[0])
}

// Return exact disjoint holes. Reject an over-budget plan before any I/O.
func (c *OutcomeCheck) gaps(total int, lines map[int]string) []lineRange {
	if total <= 0 || total > 10000 || len(lines) == 0 || total-len(lines) > maxGapLines-c.Lines {
		return nil
	}
	var out []lineRange
	for i := 1; i <= total; {
		if _, ok := lines[i]; ok {
			i++
			continue
		}
		lo := i
		for ; i <= total && i-lo < maxGapPage; i++ {
			if _, ok := lines[i]; ok {
				break
			}
		}
		out = append(out, lineRange{lo, i - 1})
		if len(out)+c.Calls > maxGapCalls {
			return nil
		}
	}
	return out
}

func (c *OutcomeCheck) read(ctx context.Context, reg *tool.Registry, kind, id string, span lineRange, total int) (string, bool) {
	if reg == nil || ctx.Err() != nil {
		return "", false
	}
	name, field := "read_"+kind, "path"
	if kind == "artifact" {
		field = "artifact_id"
	}
	def, ok := reg.Get(name)
	if !ok || def.EffectiveRisk() != tool.RiskReadOnly {
		return "", false
	}
	args, _ := json.Marshal(map[string]any{field: id, "start_line": span.first, "end_line": span.last})
	c.Calls++
	c.Lines += span.last - span.first + 1
	call := provider.ToolCall{ID: "outcome_gap_" + strconv.Itoa(c.Calls), Name: name, Arguments: args}
	r := ExecuteParallel(ctx, reg, []provider.ToolCall{call}, DefaultToolTimeout)[0]
	if r.IsError || len(r.Content) > 256<<10 || strings.Contains(r.Content, "[line truncated]") {
		return "", false
	}
	header, body, _ := strings.Cut(r.Content, "\n")
	h := pageHeader.FindStringSubmatch(header)
	if h == nil || h[1] != kind || h[2] != id || h[3] != strconv.Itoa(span.first) || h[4] != strconv.Itoa(span.last) || h[5] != strconv.Itoa(total) {
		return "", false
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(lines) != span.last-span.first+1 {
		return "", false
	}
	for i, s := range lines {
		if !strings.HasPrefix(s, strconv.Itoa(span.first+i)+": ") {
			return "", false
		}
	}
	return r.Content, true
}

func (c *OutcomeCheck) fill(ctx context.Context, reg *tool.Registry, prompt, source string, v *conflictEvidence, pages map[string]*outcomePages) {
	// Complete partially consumed artifact envelopes first. Their first
	// line may be a file header: artifact offsets are not source offsets.
	var ids []string
	for id, p := range pages {
		if path.Clean(p.file) == source && p.total > len(p.lines) && !p.invalid &&
			(p.tool == "read_file" || p.pattern == "." || p.pattern == ".*") {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		p := pages[id]
		for _, span := range c.gaps(p.total, p.lines) {
			text, ok := c.read(ctx, reg, "artifact", id, span, p.total)
			if !ok {
				return
			}
			if body := p.add(id, text); body != "" {
				v.captureOutcome(prompt, p.tool, p.file, p.pattern, body)
			}
		}
		if p.invalid || v.ambiguous || v.total > 0 && len(v.lines) == v.total {
			return
		}
	}
	// Only a numbered file envelope establishes the missing source range.
	if v.file != source || v.total == 0 || v.ambiguous {
		return
	}
	for _, span := range c.gaps(v.total, v.lines) {
		text, ok := c.read(ctx, reg, "file", source, span, v.total)
		if !ok {
			return
		}
		v.captureOutcome(prompt, "read_file", source, "", text)
		if v.ambiguous {
			return
		}
	}
}

// VerifyOutcomes rechecks a completed numeric answer against this turn.
// A nil registry permits only existing evidence. No model or grader is used.
func VerifyOutcomes(ctx context.Context, prompt, answer string, messages []provider.Message, reg *tool.Registry) OutcomeCheck {
	c := OutcomeCheck{Answer: answer}
	source := checkableSource(prompt, answer, messages)
	if source == "" || ctx.Err() != nil {
		return c
	}
	var v conflictEvidence
	pages := map[string]*outcomePages{}
	scanReview("outcome-pages", prompt, answer, messages, nil, &v, pages)
	if v.ambiguous {
		return c
	}
	if (v.body == "" || v.searchOnly) && reg != nil {
		v.body = ""
		c.fill(ctx, reg, prompt, source, &v, pages)
		v.assemble()
	}
	if ctx.Err() != nil || v.body == "" || v.ambiguous || v.file != source || v.searchOnly {
		return c
	}
	want := map[int]bool{}
	reason := v.checkOutcome(prompt, answer, nil, want)
	if len(want) == 0 {
		return c
	}
	c.Verified = true
	if reason == "" {
		return c
	}
	// Preserve the order of all supported entries. Only append missing
	// members, in a deterministic order, then verify the resulting set.
	kept := map[int]bool{}
	var result []string
	for _, s := range outcomeNumber.FindAllString(answer, -1) {
		n, err := strconv.Atoi(s)
		if err != nil || strconv.Itoa(n) != s {
			c.Verified = false
			return c
		}
		if want[n] && !kept[n] {
			result = append(result, s)
			kept[n] = true
		}
	}
	var add []int
	for n := range want {
		if !kept[n] {
			add = append(add, n)
		}
	}
	slices.Sort(add)
	for _, n := range add {
		result = append(result, strconv.Itoa(n))
	}
	candidate := strings.Join(result, ", ")
	if v.outcomeConflict(prompt, candidate, nil) == "" && candidate != answer {
		c.Answer, c.Changed = candidate, true
	}
	return c
}

// Reserve the last two model steps if this draft can already be resolved.
// No reads, no lookahead at a later continuation or its cost.
func CheckBeforeReview(ctx context.Context, prompt, answer string, messages []provider.Message, remaining int) OutcomeCheck {
	if remaining > 2 || remaining <= 0 {
		return OutcomeCheck{Answer: answer}
	}
	return VerifyOutcomes(ctx, prompt, answer, messages, nil)
}

func (s *Session) finalOutcome(ctx context.Context, prompt, answer string, messages []provider.Message, reviewed bool, remaining int) OutcomeCheck {
	if !reviewed && len(ReviewTriggers("outcome-pages", prompt, answer, messages)) > 0 {
		return CheckBeforeReview(ctx, prompt, answer, messages, remaining)
	}
	timeout := s.toolTimeout
	if timeout <= 0 {
		timeout = DefaultToolTimeout
	}
	local, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return VerifyOutcomes(local, prompt, answer, messages, s.registry)
}
