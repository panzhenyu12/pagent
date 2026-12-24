package learn

import (
	"fmt"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/skill"
)

// Keep the full operational paragraph, including conditions and exceptions.
// Store a shared procedure once. Additional methods can point to its topic.
func collectReferences(layout []sourceRef, blocks []string, guideCount int) ([]skill.Reference, string, error) {
	keep := make([]bool, len(blocks)+1)
	for i, s := range blocks {
		keep[i+1] = i >= guideCount || operational(s)
	}
	for _, g := range layout {
		for _, id := range g.Keep {
			if g.Method == "" || !slices.Contains(g.Blocks, id) {
				return nil, "", fmt.Errorf("invalid reference %d", id)
			}
			keep[id] = true
		}
	}
	var refs []skill.Reference
	owner := make([]int, len(keep))
	var index strings.Builder
	for _, g := range layout {
		if g.Method == "" || g.Example != nil || g.Retire {
			continue
		}
		title := singleLine(g.Method)
		var ids, related []int
		start := len(refs)
		flush := func() {
			if len(ids) == 0 {
				return
			}
			text := make([]string, len(ids))
			for j, id := range ids {
				owner[id] = len(refs) + 1
				text[j] = blocks[id-1]
			}
			refs = append(refs, skill.Reference{Title: title, Text: strings.Join(text, "\n\n")})
			fmt.Fprintf(&index, "%d. %s %v\n", len(refs), title, ids)
			ids = nil
		}
		size := 0
		for _, id := range g.Blocks {
			if !keep[id] {
				continue
			}
			if n := owner[id]; n != 0 {
				if !slices.Contains(related, n) {
					related = append(related, n)
				}
				continue
			}
			// Budget UTF-8 bytes so non-ASCII operations also fit a tool read.
			n := len(blocks[id-1]) + 2
			if size+n > pageRunes {
				flush()
				size = 0
			}
			ids = append(ids, id)
			size += n
		}
		flush()
		if len(related) > 0 {
			slices.Sort(related)
			if start == len(refs) {
				// Pure cross-references belong in the index, not in the procedure text.
				for _, n := range related {
					refs[n-1].Title += " / " + title
				}
			} else {
				refs[start].Title += fmt.Sprintf(" (+ %v)", related)
			}
			fmt.Fprintf(&index, "%s also uses topics %v\n", title, related)
		}
		if len(refs)-start > 1 {
			for j := start; j < len(refs); j++ {
				refs[j].Title += fmt.Sprintf(" (%d/%d)", j-start+1, len(refs)-start)
			}
		}
	}
	return refs, index.String(), nil
}
