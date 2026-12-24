package review

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

// fragments joins only numbered evidence for a unique named source. A search
// prefix can prove a newer row exists but cannot prove that a row is absent.
type fragments struct {
	lines                map[int]string
	total, size, highest int
	capped               bool
}

func (v *conflictEvidence) capture(prompt, tool, file, pattern, text string) {
	if v.ambiguous || len(text) > 256<<10 {
		return
	}
	sources := sourceFile.FindAllString(prompt, 2)
	if len(sources) != 1 || !strings.HasSuffix(sources[0], ".csv") {
		return
	}
	name := path.Clean(sources[0])
	first, last := 0, 0
	if tool == "read_file" {
		if path.Clean(file) != name {
			return
		}
		header, body, _ := strings.Cut(text, "\n")
		m := pageHeader.FindStringSubmatch(header)
		if m == nil || m[1] != "file" || path.Clean(m[2]) != name {
			return
		}
		first, _ = strconv.Atoi(m[3])
		last, _ = strconv.Atoi(m[4])
		total, _ := strconv.Atoi(m[5])
		if first < 1 || last < first || total < last || total > 10000 {
			return
		}
		if v.total != 0 && v.total != total {
			v.ambiguous = true
			return
		}
		v.total = total
		text = body
	} else if pattern != "." && pattern != ".*" {
		return
	}
	if tool == "rg_search" && strings.HasPrefix(text, "[rg_search truncated:") {
		v.capped = true
	}
	if v.lines == nil {
		v.lines = map[int]string{}
		v.file = name
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		if first == 0 && path.Clean(file) != name {
			var match bool
			line, match = strings.CutPrefix(line, name+":")
			if !match {
				continue
			}
		}
		num, row, ok := strings.Cut(line, ":")
		n, err := strconv.Atoi(num)
		if !ok || err != nil || n <= 0 || n > 10000 {
			continue
		}
		if first > 0 {
			if n < first || n > last || !strings.HasPrefix(row, " ") {
				v.ambiguous = true
				return
			}
			row = row[1:]
		}
		if prev, exists := v.lines[n]; exists {
			if prev != row {
				v.ambiguous = true
				return
			}
			continue
		}
		v.size += len(row) + 1
		if v.size > 256<<10 {
			v.ambiguous = true
			return
		}
		v.lines[n] = row
		v.highest = max(n, v.highest)
	}
}

func (v *conflictEvidence) assemble() {
	if v.ambiguous || (v.capped && v.total == 0) || v.lines == nil || len(v.lines) != v.highest || (v.total != 0 && v.highest != v.total) {
		return
	}
	var data strings.Builder
	for i := 1; i <= len(v.lines); i++ {
		data.WriteString(v.lines[i])
		data.WriteByte('\n')
	}
	v.body = data.String()
	v.searchOnly = v.total == 0
}

var exclusion = regexp.MustCompile(`(?i)\bexclude ([a-z_]\w*)\s*=\s*([\w-]+) before grouping\b|先排除\s*([a-z_]\w*)\s*为\s*([\w-]+)\s*的记录|\bexclude ([\w-]+) rows before grouping\b`)
var restriction = regexp.MustCompile(`(?i)\b(?:exclude|excluding|ignore|unless|except|filter|where|skip|without|include)\b|排除|忽略|过滤|跳过|只保留`)

func (v *conflictEvidence) predicate(prompt string, cols map[string]int) (func([]string) bool, bool) {
	if v.lines == nil {
		return nil, true
	}
	matches := exclusion.FindAllStringSubmatch(prompt, 2)
	if len(matches) == 0 {
		return nil, !restriction.MatchString(prompt)
	}
	if len(matches) != 1 || restriction.MatchString(exclusion.ReplaceAllString(prompt, "")) || allRows.MatchString(prompt) {
		return nil, false
	}
	m := matches[0]
	field, omit := m[1], m[2]
	if field == "" {
		field, omit = m[3], m[4]
	}
	if field == "" {
		field, omit = "state", m[5]
	}
	idx, ok := cols[field]
	if !ok {
		return nil, false
	}
	return func(row []string) bool { return row[idx] != omit }, true
}
