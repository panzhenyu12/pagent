package review

import (
	"encoding/csv"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

var (
	outputColumns = regexp.MustCompile(`(?i)(?:\bformat|格式)\s*[:：]?\s*([a-z_]\w*):([a-z_]\w*):seq\b`)
	newestKey     = regexp.MustCompile(`(?i)(?:\b(?:latest|max(?:imum)?) seq (?:per|for each) |每个\s*)([a-z_]\w*)\b`)
	allRows       = regexp.MustCompile(`(?i)\ball rows (?:are )?eligible\b|全部行参与`)
	explicitPass  = regexp.MustCompile(`(?i)^(?:(?:all )?(?:tests?|checks?|suite|build) (?:passed|succeeded|green)|(?:测试|用例|检查|构建)(?:全部|均|已)?(?:通过|成功))[.!。！]?$`)
)

// Track only evidence from the current turn. Never put user data in a bounce.
type conflictEvidence struct {
	fragments
	failedTest, failedBuild bool
	file, body              string
	ambiguous, searchOnly   bool
}

func (v *conflictEvidence) observe(name, file, command string, r provider.ToolResult) {
	switch name {
	case "write_file":
		v.failedTest, v.failedBuild = false, false
		v.ambiguous = true
	case "exec":
		if strings.ContainsAny(command, ";&|$<>\n\r\x60") {
			return
		}
		header, _, _ := strings.Cut(r.Content, "\n")
		code, err := strconv.Atoi(strings.TrimPrefix(header, "exit_code: "))
		failed := !r.IsError && err == nil && strings.HasPrefix(header, "exit_code: ") && code > 0
		if testCommand.MatchString(command) {
			v.failedTest = failed
		}
		if buildCommand.MatchString(command) {
			v.failedBuild = failed
		}
	case "read_file":
		if r.IsError || !strings.HasSuffix(file, ".csv") {
			return
		}
		header, body, _ := strings.Cut(r.Content, "\n")
		m := pageHeader.FindStringSubmatch(header)
		if m == nil || m[1] != "file" || path.Clean(m[2]) != path.Clean(file) || m[3] != "1" || m[4] != m[5] || len(body) > 256<<10 {
			return
		}
		lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
		if strconv.Itoa(len(lines)) != m[5] {
			return
		}
		for i, line := range lines {
			s, ok := strings.CutPrefix(line, strconv.Itoa(i+1)+": ")
			if !ok {
				return
			}
			lines[i] = s
		}
		body = strings.Join(lines, "\n")
		if v.file != "" && (v.file != file || v.body != body) {
			v.ambiguous = true
		}
		v.file, v.body = file, body
	}
}

// Only whole-file searches with contiguous, numbered lines supply rows.
// Unlike read_file, this format has no total. Never infer an absent seq.
func (v *conflictEvidence) search(file, pattern, text string) {
	if file == "" || !strings.HasSuffix(file, ".csv") || (pattern != "." && pattern != ".*") || len(text) > 256<<10 {
		return
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, line := range lines {
		row, ok := strings.CutPrefix(line, strconv.Itoa(i+1)+":")
		if !ok {
			return
		}
		lines[i] = row
	}
	body := strings.Join(lines, "\n")
	if v.file != "" && (v.file != file || v.body != body) {
		v.ambiguous = true
	}
	v.file, v.body = file, body
	v.searchOnly = true
}

var singleLine = regexp.MustCompile(`(?i)\b(?:one|single) (?:comma-separated )?line only\b|只输出一行`)
var integerSeq = regexp.MustCompile(`(?i)\binteger seq\b|seq 为整数`)

func (v *conflictEvidence) reasons(prompt, draft string, contract bool) []string {
	var out []string
	claim := explicitPass.MatchString(strings.TrimSpace(draft))
	if claim && v.failedTest && testClaim.MatchString(draft) {
		out = append(out, "test_failed")
	}
	if claim && v.failedBuild && buildClaim.MatchString(draft) {
		out = append(out, "build_failed")
	}
	if contract {
		draft = strings.TrimSpace(draft)
		if singleLine.MatchString(prompt) && strings.ContainsAny(draft, "\r\n") {
			return append(out, "line_count")
		}
		if integerSeq.MatchString(prompt) && len(outputColumns.FindAllString(prompt, 2)) == 1 && !strings.ContainsAny(draft, "\r\n") {
			for item := range strings.SplitSeq(draft, ",") {
				f := strings.Split(item, ":")
				if len(f) == 3 {
					if _, err := strconv.Atoi(strings.TrimSpace(f[2])); err != nil {
						return append(out, "sequence_type")
					}
				}
			}
		}
	}
	if !v.ambiguous && v.body != "" {
		if reason := v.rowConflict(prompt, draft, contract); reason != "" {
			out = append(out, reason)
		}
	}
	return out
}

// Only compare explicit source coordinates. Do not infer keys from examples,
// run source code or count missing rows as proof of a contradiction.
func (v *conflictEvidence) rowConflict(prompt, draft string, contract bool) string {
	file, body := v.file, v.body
	schema := outputColumns.FindAllStringSubmatch(prompt, 2)
	if len(schema) != 1 || strings.ContainsAny(draft, "\r\n") {
		return ""
	}
	sources := sourceFile.FindAllString(prompt, -1)
	if len(sources) != 1 || path.Clean(sources[0]) != path.Clean(file) {
		return ""
	}
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil || len(rows) < 2 {
		return ""
	}
	cols := map[string]int{}
	for i, h := range rows[0] {
		if _, exists := cols[h]; exists {
			return ""
		}
		cols[h] = i
	}
	a, ka := cols[schema[0][1]]
	b, kb := cols[schema[0][2]]
	seq, ks := cols["seq"]
	if !ka || !kb || !ks || a == b || a == seq || b == seq {
		return ""
	}
	key := -1
	// A filtered projection is valid only when the predicate precedes grouping.
	filter, ok := v.predicate(prompt, cols)
	if !ok {
		return ""
	}

	latest := newestKey.FindAllStringSubmatch(prompt, 2)
	if len(latest) == 1 && (filter != nil || allRows.MatchString(prompt)) && (!strings.Contains(latest[0][0], "每个") || strings.Contains(prompt, latest[0][0]+" 的最大 seq")) {
		if k, ok := cols[latest[0][1]]; ok && (k == a || k == b) {
			key = k
		}
	}
	bySeq := map[int][]string{}
	last := map[string]int{}
	for _, r := range rows[1:] {
		n, err := strconv.Atoi(r[seq])
		if err != nil || n < 0 || bySeq[n] != nil {
			return ""
		}
		bySeq[n] = r
		if key >= 0 && (filter == nil || filter(r)) {
			last[r[key]] = max(last[r[key]], n)
		}
	}
	seen := map[string]bool{}
	reason := ""
	for item := range strings.SplitSeq(strings.TrimSpace(draft), ",") {
		fields := strings.Split(strings.TrimSpace(item), ":")
		if len(fields) != 3 {
			return ""
		}
		n, err := strconv.Atoi(fields[2])
		if err != nil || n < 0 {
			return ""
		}
		r := bySeq[n]
		if r == nil && v.searchOnly {
			return ""
		}
		if r != nil && key >= 0 {
			if v.lines != nil && seen[r[key]] {
				return "duplicate_key"
			}
			seen[r[key]] = true
		}
		if r == nil || fields[0] != r[a] || fields[1] != r[b] {
			reason = "row_mismatch"
		} else if filter != nil && !filter(r) {
			reason = "excluded_row"
		} else if key >= 0 && last[r[key]] > n && reason == "" {
			reason = "superseded_row"
		}
	}
	if contract && reason == "" && key >= 0 && len(seen) < len(last) && completeRequest.MatchString(prompt) && !limitedRequest.MatchString(prompt) {
		return "missing_key"
	}
	return reason
}
