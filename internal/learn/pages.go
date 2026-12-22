package learn

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Pages are frozen from a catalog hit. A follow-up may select page numbers,
// never a filesystem path, a tool, or content outside the selected skill.
const (
	pageRunes       = 8000
	maxPages        = 16
	maxPageRequests = 2
)

type skillPages struct {
	parts []string
	seen  map[int]bool
}

func indexPages(body, query string) (*skillPages, string) {
	pages := &skillPages{seen: map[int]bool{}}
	var index strings.Builder
	var lines []string
	size := 0
	start := 1
	flush := func() {
		if len(lines) == 0 {
			return
		}
		pages.parts = append(pages.parts, strings.Join(lines, "\n"))
		var headings []string
		for _, line := range lines {
			if strings.HasPrefix(line, "#") {
				headings = append(headings, line)
			}
		}
		if len(headings) == 0 {
			headings = []string{lines[0]}
		}
		fmt.Fprintf(&index, "page %d (lines %d-%d): %s\n", len(pages.parts), start, start+len(lines)-1, truncateRunes(strings.Join(headings, " / "), 160))
		start += len(lines)
		size, lines = 0, nil
	}
	for _, line := range strings.Split(body, "\n") {
		n := utf8.RuneCountInString(line)
		if n > pageRunes {
			return nil, ""
		}
		if size+n > pageRunes {
			flush()
		}
		if len(pages.parts) >= maxPages {
			return nil, ""
		}
		lines = append(lines, line)
		size += n + 1
	}
	flush()
	// Integer overlap and a stable first-page tie break keep the prefix repeatable.
	terms := featureVector(query)
	best, score := 1, -1
	for i, part := range pages.parts {
		hits := 0
		for term := range featureVector(part) {
			if terms[term] > 0 {
				hits++
			}
		}
		if hits > score {
			best, score = i+1, hits
		}
	}
	index.WriteString("Partial skill. The program preserves all other pages. Before editing an unseen rule, return only JSON {\"action\":\"read_more\",\"skill_name\":\"exact-name\",\"pages\":[2]} with one or two unseen page numbers. At most two follow-ups. Do not call a tool.\n")
	first, _ := pages.read([]int{best})
	return pages, index.String() + first
}

func (p *skillPages) read(ids []int) (string, error) {
	if p == nil || len(ids) == 0 || len(ids) > 2 {
		return "", fmt.Errorf("learn: expected one or two skill pages")
	}
	var b strings.Builder
	for _, id := range ids {
		if id < 1 || id > len(p.parts) || p.seen[id] {
			return "", fmt.Errorf("learn: invalid or repeated skill page %d", id)
		}
		p.seen[id] = true
		fmt.Fprintf(&b, "<page number=\"%d\">\n%s\n</page>\n", id, p.parts[id-1])
	}
	return b.String(), nil
}

func (p *skillPages) includes(line string) bool {
	if p == nil || line == "" {
		return true
	}
	for i, part := range p.parts {
		if p.seen[i+1] && strings.Contains("\n"+part+"\n", "\n"+line+"\n") {
			return true
		}
	}
	return false
}

// A resumed conflict has no live page history. Re-read only pages containing
// its exact original targets. Unseen targets remain ineligible for edits.
func (p *skillPages) restoreTargets(changes []Change) (string, error) {
	if p == nil {
		return "", nil
	}
	p.seen = map[int]bool{}
	var b strings.Builder
	for _, c := range changes {
		for _, line := range []string{c.Target, c.Also} {
			if p.includes(line) || len(p.seen) >= 1+maxPageRequests*2 {
				continue
			}
			for i, part := range p.parts {
				if strings.Contains("\n"+part+"\n", "\n"+line+"\n") {
					page, err := p.read([]int{i + 1})
					if err != nil {
						return "", err
					}
					b.WriteString(page)
					break
				}
			}
		}
	}
	return b.String(), nil
}
