package skill

import (
	"crypto/sha256"
	"fmt"
)

// Use is one skill in one turn. Version identifies exact file bytes, including
// manual edits. It never contains a path, user text, tool arguments or output.
type Use struct {
	ReadStep           int    `json:"read_step,omitempty"`
	AdoptStep          int    `json:"adopt_step,omitempty"`
	Name               string `json:"name"`
	Version            string `json:"version,omitempty"`
	SuggestionSource   string `json:"suggestion_source,omitempty"`
	Suggested          bool   `json:"suggested,omitempty"`
	Requested          bool   `json:"requested,omitempty"`
	Read               bool   `json:"read,omitempty"`
	Truncated          bool   `json:"truncated,omitempty"`
	Revisited          bool   `json:"revisited,omitempty"`
	Complete           bool   `json:"complete,omitempty"`
	CitedActions       int    `json:"cited_actions,omitempty"`
	UnmatchedCitations int    `json:"unmatched_citations,omitempty"`
	Adopted            bool   `json:"adopted,omitempty"`
	Check              string `json:"check,omitempty"`
	Reminder           bool   `json:"reminder,omitempty"`
}

func Revision(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw))[:16] }

type Suggestion struct {
	Name, Version, Advice, Source string
}
