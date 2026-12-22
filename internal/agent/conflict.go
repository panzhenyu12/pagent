package agent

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
	failedTest, failedBuild bool
	file, body              string
	ambiguous               bool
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

func (v *conflictEvidence) reasons(prompt, draft string) []string {
	var out []string
	claim := explicitPass.MatchString(strings.TrimSpace(draft))
	if claim && v.failedTest && testClaim.MatchString(draft) {
		out = append(out, "test_failed")
	}
	if claim && v.failedBuild && buildClaim.MatchString(draft) {
		out = append(out, "build_failed")
	}
	if !v.ambiguous && v.body != "" {
		if reason := rowConflict(prompt, draft, v.file, v.body); reason != "" {
			out = append(out, reason)
		}
	}
	return out
}

// Only compare explicit source coordinates. Do not infer keys from examples,
// run source code or count missing rows as proof of a contradiction.
func rowConflict(prompt, draft, file, body string) string {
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
	// Only an explicit unfiltered last-write contract justifies a stale claim.
	latest := newestKey.FindAllStringSubmatch(prompt, 2)
	if len(latest) == 1 && allRows.MatchString(prompt) && (!strings.Contains(latest[0][0], "每个") || strings.Contains(prompt, latest[0][0]+" 的最大 seq")) {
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
		if key >= 0 {
			last[r[key]] = max(last[r[key]], n)
		}
	}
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
		if r == nil || fields[0] != r[a] || fields[1] != r[b] {
			reason = "row_mismatch"
		} else if key >= 0 && last[r[key]] > n && reason == "" {
			reason = "superseded_row"
		}
	}
	return reason
}
