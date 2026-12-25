package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// Serialized with checkpoint updates. This list never occupies a learning
// slot or contributes an approval to the transcript.
func (l *learningController) suggestions(file *learn.ReviewFile, catalog []skill.Skill, add []learn.Suggestion, dismiss string) ([]learn.Suggestion, error) {
	items, err := file.Suggestions(l.advice, catalog, add, dismiss)
	if file == nil && err == nil {
		l.advice = items
	}
	return items, err
}

func (l *learningController) findSuggestion(id string, dismiss bool) (*learn.Suggestion, string, error) {
	l.reviewMu.Lock()
	defer l.reviewMu.Unlock()
	file, err := l.reviewFile()
	if err != nil {
		return nil, "", err
	}
	catalog := l.catalog.List()
	items, err := l.suggestions(file, catalog, nil, "")
	if err != nil {
		return nil, "", err
	}
	if id != "" {
		for _, s := range items {
			if s.ID() != id {
				continue
			}
			if !dismiss {
				return &s, "", nil
			}
			_, err = l.suggestions(file, catalog, nil, id)
			return nil, "Suggestion dismissed. Skills unchanged.", err
		}
		return nil, "", fmt.Errorf("unknown or outdated suggestion · /learn --suggestions")
	}
	if len(items) == 0 {
		return nil, "", nil
	}
	var b strings.Builder
	for _, s := range items {
		var guides []string
		for _, r := range s.Refs {
			if !slices.Contains(guides, r.Name) {
				guides = append(guides, r.Name)
			}
		}
		issue := s.Issue
		if s.RecheckOf != "" {
			issue += " · changed after approval, recheck required"
		}
		fmt.Fprintf(&b, "%s · %s · %s %s · %s\n  Before · %s\n  After · %s\n", s.ID(), issue, s.Action, s.Target, strings.Join(guides, ", "), s.Before, s.After)
	}
	return nil, b.String() + "/learn --manage @ID to preview · /learn --dismiss @ID to discard · no Skills changed", nil
}
