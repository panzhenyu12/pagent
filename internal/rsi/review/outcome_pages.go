package review

import (
	"path"
	"strconv"
	"strings"
)

// Reassemble only pages actually read in this turn. The preview and the
// opaque handle alone never establish which rows were returned.
type outcomePages struct {
	tool, file, pattern string
	total, size         int
	lines               map[int]string
	invalid             bool
}

func (p *outcomePages) add(id, content string) string {
	header, body, _ := strings.Cut(content, "\n")
	h := pageHeader.FindStringSubmatch(header)
	if p.invalid || h == nil || h[1] != "artifact" || h[2] != id || strings.Contains(body, "[line truncated]") {
		return ""
	}
	lo, _ := strconv.Atoi(h[3])
	hi, _ := strconv.Atoi(h[4])
	n, _ := strconv.Atoi(h[5])
	if lo < 1 || hi < lo || n < hi || n > 10000 || (p.total != 0 && p.total != n) {
		p.invalid = true
		return ""
	}
	p.total = n
	if p.lines == nil {
		p.lines = make(map[int]string)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		index, row, ok := strings.Cut(line, ": ")
		i, err := strconv.Atoi(index)
		if !ok || err != nil || i < lo || i > hi {
			return ""
		}
		if prev, seen := p.lines[i]; seen {
			if prev != row {
				p.invalid = true
				return ""
			}
			continue
		}
		p.size += len(row) + 1
		if p.size > 256<<10 {
			p.invalid = true
			return ""
		}
		p.lines[i] = row
	}
	if len(p.lines) != n {
		return ""
	}
	var buf strings.Builder
	for i := 1; i <= n; i++ {
		buf.WriteString(p.lines[i])
		buf.WriteByte('\n')
	}
	return buf.String()
}

// A full-file search must have a continuous sequence of source line numbers.
// Directory hits or capped searches do not establish completeness.
func (v *conflictEvidence) captureOutcome(prompt, tool, file, pattern, text string) {
	v.capture(prompt, tool, file, pattern, text)
	if tool != "rg_search" || file == "" || path.Clean(file) != v.file || (pattern != "." && pattern != ".*") || len(text) > 256<<10 {
		return
	}
	n := 0
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		n++
		if !strings.HasPrefix(line, strconv.Itoa(n)+":") {
			return
		}
	}
	if v.total > 0 && v.total != n {
		v.ambiguous = true
		return
	}
	v.total = n
}

// A single standalone list is interpretable even with surrounding prose.
// Abstain if there are multiple candidate lists. Never mine numbers in prose.
func outcomeAnswer(draft string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(draft), "、", ",")
	if outcomeList.MatchString(clean) {
		return clean
	}
	var result string
	for line := range strings.SplitSeq(clean, "\n") {
		line = strings.TrimSpace(line)
		for _, mark := range []string{"**", "`"} {
			if len(line) > 2*len(mark) && strings.HasPrefix(line, mark) && strings.HasSuffix(line, mark) {
				line = strings.TrimSpace(line[len(mark) : len(line)-len(mark)])
			}
		}
		if outcomeList.MatchString(line) {
			if result != "" {
				return ""
			}
			result = line
		}
	}
	return result
}
