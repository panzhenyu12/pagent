package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestFeedbackWorkspaceVersionCuesAndPrivacy(t *testing.T) {
	root := t.TempDir()
	r := saveVersion(t, root, "", initial(), 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	catalog := skill.NewCatalog(ss)
	workspace := t.TempDir()
	f, err := NewFeedback(root, workspace, catalog)
	if err != nil {
		t.Fatal(err)
	}
	u := skill.Use{Name: "trace", Version: currentRevision(ss[0]), Suggested: true, Read: true, ReadStep: 2, Complete: true, Adopted: true, AdoptStep: 4, Check: "passed"}
	if err := f.Record([]skill.Use{u}, TurnCost{Steps: 7, Calls: 9, Tokens: 56, CacheRead: 23, Timeouts: 2}); err != nil {
		t.Fatal(err)
	}
	query := "unmatched routing wordlist private-content"
	if len(f.Recall(query)) != 0 {
		t.Fatal("unexpected hit")
	}
	if text, _ := f.Report(""); !strings.Contains(text, "usefulness unknown") {
		t.Fatal(text)
	}
	if err = f.Vote(u, "helpful", query); err != nil {
		t.Fatal(err)
	}
	reload, _ := NewFeedback(root, workspace, catalog)
	if hits := reload.Recall(query + " additional"); len(hits) != 1 || hits[0].Name != "trace" {
		t.Fatal(hits)
	}
	if timeline, _ := reload.Timeline("trace"); !strings.Contains(timeline, "2.0/4.0") || !strings.Contains(timeline, "7.0/9.0/56.0/23.0") || !strings.Contains(timeline, "timeouts 2") {
		t.Fatal(timeline)
	}
	if text := readVersion(t, filepath.Join(f.dir, "usage.json")); strings.Contains(text, "private-content") || strings.Contains(text, workspace) {
		t.Fatal("raw input persisted")
	}
	other, _ := NewFeedback(root, t.TempDir(), catalog)
	if len(other.Recall(query)) != 0 {
		t.Fatal("workspace crossover")
	}
	if err = f.Vote(u, "misleading", query); err != nil {
		t.Fatal(err)
	}
	if len(f.Recall(query)) != 0 || !strings.Contains(f.Recall("trace")[0].Advice, "negative") {
		t.Fatal("missing warning")
	}
	if err = os.WriteFile(r.SkillPath, []byte(before+"\nnew"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = f.Vote(u, "stale", query); err == nil {
		t.Fatal("rated obsolete version")
	}
	if hits := f.Recall("trace"); len(hits) != 1 || hits[0].Advice != "" {
		t.Fatal("new revision inherited rating")
	}
}

func TestFeedbackCountersDoNotLoseConcurrentUpdates(t *testing.T) {
	root := t.TempDir()
	f, _ := NewFeedback(root, root, skill.NewCatalog(nil))
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		go func() {
			errs <- f.Record([]skill.Use{{Name: "demo", Version: "abc", Read: true}}, TurnCost{Steps: 4, Tokens: 50})
		}()
	}
	for i := 0; i < 6; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	all, err := f.load()
	if err != nil || all["demo@abc"].Read != 6 {
		t.Fatal(all, err)
	}
}

func TestCitationsAreCountedPerAction(t *testing.T) {
	root := t.TempDir()
	f, err := NewFeedback(root, root, skill.NewCatalog([]skill.Skill{{Name: "unused"}}))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := f.Report("unused"); err != nil || !strings.Contains(s, "Visible in current Skill index") {
		t.Fatal(s, err)
	}
	u := skill.Use{Name: "example", Version: "0123456789abcdef", Read: true, Adopted: true, CitedActions: 4, UnmatchedCitations: 1}
	if err = f.Record([]skill.Use{u}, TurnCost{}); err != nil {
		t.Fatal(err)
	}
	for _, report := range []func(string) (string, error){f.Report, f.Timeline} {
		line, err := report("example")
		if err != nil || !strings.Contains(line, "adopted turns 1 · explicitly cited actions 4 · unmatched citations 1") {
			t.Fatal(line, err)
		}
	}
}
