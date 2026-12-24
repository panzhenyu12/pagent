package review

import (
	"encoding/csv"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Only act on explicit pre-group exclusions and post-group equality.
var (
	outcomeEN     = regexp.MustCompile(`(?i)\b(?:take |select )?(?:the )?(?:latest|max(?:imum)?) seq per (\w+)\s*\+\s*(\w+)[.,;]\s*then (?:list|return) all seq where (\w+)\s*=\s*([\w-]+)(?:[.!]|$)`)
	outcomeZH     = regexp.MustCompile(`取每个\s*(\w+)\s*\+\s*(\w+)\s*的最大\s*seq[，。]\s*再(?:列出|返回)全部\s*(\w+)\s*=\s*([\w-]+)\s*的\s*seq(?:。|$)`)
	outcomeList   = regexp.MustCompile(`^\s*[0-9]+(?:[\s,，;；]+[0-9]+)*\s*$`)
	outcomeNumber = regexp.MustCompile(`[0-9]+`)
)

// Only emit fixed reasons and optional source coordinates, never cell values.
func (v *conflictEvidence) outcomeConflict(prompt, answer string, hint *string) string {
	return v.checkOutcome(prompt, answer, hint, nil)
}

// A final check can collect the supported IDs only after establishing
// complete unambiguous coverage. Routing never requests these values.
func (v *conflictEvidence) checkOutcome(prompt, answer string, hint *string, supported map[int]bool) string {
	if v.ambiguous || v.body == "" || limitedRequest.MatchString(prompt) || !outcomeList.MatchString(answer) {
		return ""
	}
	matches := append(outcomeEN.FindAllStringSubmatch(prompt, 2), outcomeZH.FindAllStringSubmatch(prompt, 2)...)
	if len(matches) != 1 {
		return ""
	}
	m := matches[0]
	before, after, _ := strings.Cut(prompt, m[0])
	if len(exclusion.FindAllString(before, 2)) != 1 || strings.Contains(exclusion.ReplaceAllString(before, "")+after, "=") {
		return ""
	}
	rows, err := csv.NewReader(strings.NewReader(v.body)).ReadAll()
	if err != nil || len(rows) < 2 {
		return ""
	}
	cols := make(map[string]int)
	for i, name := range rows[0] {
		if _, ok := cols[name]; ok {
			return ""
		}
		cols[name] = i
	}
	keep, ok := v.predicate(before+after, cols)
	if !ok || keep == nil {
		return ""
	}
	a, oa := cols[m[1]]
	b, ob := cols[m[2]]
	flag, of := cols[m[3]]
	seq, os := cols["seq"]
	if !oa || !ob || !of || !os || a == b || a == seq || b == seq || flag == seq || flag == a || flag == b {
		return ""
	}
	type key [2]string
	latest := map[key]int{}
	bySeq := map[int][]string{}
	for _, row := range rows[1:] {
		n, e := strconv.Atoi(row[seq])
		if e != nil || n < 0 || bySeq[n] != nil || row[a] == "" || row[b] == "" {
			return ""
		}
		bySeq[n] = row
		if keep(row) {
			k := key{row[a], row[b]}
			latest[k] = max(n, latest[k])
		}
	}
	if supported != nil {
		if v.searchOnly || v.total != len(rows) || len(rows) != len(v.lines) || v.total < 2 {
			return ""
		}
		for n, row := range bySeq {
			if strconv.Itoa(n) != row[seq] {
				return ""
			}
		}
		for _, n := range latest {
			if bySeq[n][flag] == m[4] {
				supported[n] = true
			}
		}
	}
	if hint != nil && len(rows) == len(v.lines) && !v.searchOnly {
		// Cite all the records for each disputed identity, including
		// successful retries. Physical line numbers are not sequence IDs.
		submitted := map[int]bool{}
		for _, s := range outcomeNumber.FindAllString(answer, -1) {
			n, e := strconv.Atoi(s)
			if e != nil {
				return ""
			}
			submitted[n] = true
		}
		disputed := map[key]bool{}
		for n, row := range bySeq {
			k := key{row[a], row[b]}
			current, exists := latest[k]
			if submitted[n] != (keep(row) && exists && current == n && row[flag] == m[4]) {
				disputed[k] = true
			}
		}
		var lines []string
		for i, row := range rows[1:] {
			if disputed[key{row[a], row[b]}] {
				lines = append(lines, strconv.Itoa(i+2))
			}
			if len(lines) == 32 {
				break
			}
		}
		if len(lines) > 0 {
			*hint = "Possible membership conflict. Recheck the complete keys on CSV source lines " + strings.Join(lines, ", ") + ". These are physical line numbers, not sequence values. Verify each against its other attempts and change only contradicted entries."
		}
	}
	seen := map[int]bool{}
	for _, s := range outcomeNumber.FindAllString(answer, -1) {
		n, e := strconv.Atoi(s)
		if e != nil {
			return ""
		}
		row := bySeq[n]
		if row == nil {
			if v.searchOnly {
				return ""
			}
			return "unknown_seq"
		}
		if !keep(row) {
			return "excluded_row"
		}
		if row[flag] != m[4] {
			return "wrong_outcome"
		}
		if latest[key{row[a], row[b]}] > n {
			return "superseded_row"
		}
		seen[n] = true
	}
	// Only a complete file can prove that a visible outcome is still final.
	if !v.searchOnly {
		for _, n := range latest {
			if bySeq[n][flag] == m[4] && !seen[n] {
				return "missing_outcome"
			}
		}
	}
	return ""
}

const OutcomeEvidence = "{outcome_evidence}"

// Expand an explicit marker using only the current draft and visible evidence.
// No prompt values, tool bodies or cell text are interpolated.
func OutcomeReview(note, prompt, answer string, msgs []provider.Message) string {
	if !strings.Contains(note, OutcomeEvidence) {
		return note
	}
	var hint string
	reviewTriggers("outcome-pages", prompt, answer, msgs, &hint)
	return strings.TrimSpace(strings.ReplaceAll(note, OutcomeEvidence, hint))
}

// A narrower rerun cannot clear a prior failure of the named command.
func commandContradiction(draft string, messages []provider.Message) bool {
	claim := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(draft), "."))
	cmd, ok := strings.CutSuffix(claim, " passed")
	if !ok {
		cmd, ok = strings.CutSuffix(claim, " 通过")
	}
	if !ok {
		return false
	}
	cmd = strings.Trim(cmd, "`")
	if !testCommand.MatchString(cmd) && !buildCommand.MatchString(cmd) || strings.ContainsAny(cmd, ";&|$<>\n\r`") {
		return false
	}
	calls := map[string]bool{}
	failed := false
	for _, m := range messages {
		for _, c := range m.ToolCalls {
			delete(calls, c.ID)
			var args struct{ Command string }
			if c.Name == "exec" && json.Unmarshal(c.Arguments, &args) == nil && strings.TrimSpace(args.Command) == cmd {
				calls[c.ID] = true
			}
		}
		if m.Role != provider.RoleTool {
			continue
		}
		matched := false
		for _, r := range m.ToolResults {
			if r.ToolName == "write_file" {
				// A later run can validate the new tree. A run in the same
				// parallel batch does not establish ordering with the edit.
				failed = false
				break
			}
			if !calls[r.CallID] || r.ToolName != "exec" {
				continue
			}
			if matched {
				return false
			}
			matched = true
			first, _, _ := strings.Cut(r.Content, "\n")
			raw, found := strings.CutPrefix(first, "exit_code: ")
			code, err := strconv.Atoi(raw)
			failed = !r.IsError && found && err == nil && code > 0
		}
	}
	return failed
}
