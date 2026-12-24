package skill

import (
	"fmt"
	"strings"
)

// References live in the same versioned Markdown as the guide. An explicit
// closing marker keeps later /learn additions visible on the first read.
const (
	referencesStart = "<!-- pagent:references -->"
	referenceTopic  = "<!-- pagent:topic -->"
	referencesEnd   = "<!-- /pagent:references -->"
)

type Reference struct {
	Title string
	Text  string
}

func JoinReferences(guide string, refs []Reference) string {
	if len(refs) == 0 {
		return guide
	}
	var b strings.Builder
	b.WriteString(guide)
	b.WriteString("\n\n" + referencesStart + "\n")
	for _, r := range refs {
		fmt.Fprintf(&b, "%s\n## %s\n\n%s\n\n", referenceTopic, r.Title, r.Text)
	}
	b.WriteString(referencesEnd)
	return b.String()
}

// Older and malformed manuals remain readable as plain Markdown.
func SplitReferences(raw string) (string, []Reference) {
	guide, rest, ok := strings.Cut(raw, "\n\n"+referencesStart+"\n")
	if !ok {
		return raw, nil
	}
	index, tail, ok := strings.Cut(rest, "\n\n"+referencesEnd)
	if !ok || !strings.HasPrefix(index, referenceTopic+"\n## ") {
		return raw, nil
	}
	var refs []Reference
	for _, entry := range strings.Split(index, "\n\n"+referenceTopic+"\n## ") {
		heading, text, ok := strings.Cut(strings.TrimPrefix(entry, referenceTopic+"\n## "), "\n\n")
		if !ok || strings.Contains(heading, "\n") || heading == "" || text == "" {
			return raw, nil
		}
		refs = append(refs, Reference{heading, text})
	}
	return guide + tail, refs
}

func ReferenceIndex(refs []Reference) string {
	if len(refs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Operational references\nUse read_skill with the same name and topic number before executing the relevant procedure.\n")
	for i, r := range refs {
		fmt.Fprintf(&b, "%d. %s\n", i+1, r.Title)
	}
	return b.String()
}
