package learn

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const adviceExample = `{"issue":"fragmentation","action":"combine","target":"trace","before":"Scattered timing rules","after":"Keep both checks together","evidence":[{"name":"trace","quote":"Check UTC timestamps"},{"name":"clock","quote":"Record the timezone"}]}`

func suggestionFixture(t *testing.T) (string, []skill.Skill) {
	t.Helper()
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	saveVersion(t, root, "", &Proposal{Action: "create", SkillName: "clock", Description: "Event timing", MarkdownBody: "- Record the timezone."}, 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ss {
		ss[i].Scope = "workspace"
	}
	return root, ss
}

func TestSuggestionSurvivesSkipAndUsesOnlyReadEvidence(t *testing.T) {
	root, ss := suggestionFixture(t)
	var tips []Suggestion
	opts := ReviewOptions{OnSuggestions: func(got []Suggestion) { tips = got }}
	ask := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("reconcile events")}}
	bad := strings.Replace(adviceExample, "Record the timezone", "Unverified excerpt", 1)
	batch := `{"proposals":[],"suggestions":[42,` + bad + "," + adviceExample + `]}`
	p := &stubProvider{replies: []string{initialTask, `{"inspect":["trace","clock"]}`, batch, noGaps}}
	out, _, err := DistillBatch(t.Context(), p, ask, ss, "", Context, opts)
	if err != nil || len(out) != 1 || out[0].Action != "skip" || len(p.reqs) != 4 || len(tips) != 1 {
		t.Fatal(out, tips, err)
	}
	for i, r := range p.reqs {
		text := r.Messages[len(r.Messages)-1].Content
		if strings.Contains(text, suggestionPrompt) != (i == 1 || i == 2) || strings.Contains(text, compareBeforeRouting) != (i == 1) || strings.Contains(text, "Scattered timing rules") {
			t.Fatal("routing leaked into task or coverage")
		}
	}
	a := tips[0]
	if !a.Current(ss) || len(a.Refs) != 2 {
		t.Fatal(a)
	}
	f, err := NewReviewFile(root, root, "test")
	if err != nil {
		t.Fatal(err)
	}
	items, err := f.Suggestions(nil, ss, append(tips, a), "")
	if err != nil || len(items) != 1 {
		t.Fatal(err, items)
	}
	raw := readVersion(t, f.path+".suggestions")
	if strings.Contains(raw, "Record the timezone") || strings.Contains(raw, root) {
		t.Fatal("raw reference stored")
	}
	info, err := os.Stat(f.path + ".suggestions")
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("expected private file")
	}
	model := &stubProvider{reply: `{"action":"archive","target":"trace","summary":"different","quote":"Check UTC timestamps"}`}
	if _, _, err = a.Preview(t.Context(), model, ask, Context, ss, root, ""); err == nil {
		t.Fatal("silently escalated to archive")
	}
	model = &stubProvider{reply: `{"action":"combine","target":"trace","summary":"Consolidate","edits":[{"source":"clock","before":"- Check UTC timestamps.","after":"- Check UTC timestamps and record the timezone.","quote":"Record the timezone"}]}`}
	plan, _, err := a.Preview(t.Context(), model, ask, Context, ss, root, "")
	if err != nil || len(model.reqs) != 1 || plan.Action != "combine" || plan.LinesRemoved != 1 || plan.LinesAdded != 1 {
		t.Fatal(err, plan)
	}
	source, _ := findSkillByName(ss, "clock")
	if err = os.WriteFile(source.AbsPath, []byte("manual change"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.Preview(t.Context(), model, ask, Context, ss, root, ""); err == nil || len(model.reqs) != 1 {
		t.Fatal("stale advice sent to provider")
	}
	if _, err = Apply(root, "", plan); err == nil {
		t.Fatal("stale preview applied")
	}
	if items, err = f.Suggestions(nil, ss, nil, ""); err != nil || len(items) != 0 {
		t.Fatal("stale recommendation", err)
	}
}

func TestSuggestionScopePagesAndIndependentMode(t *testing.T) {
	_, ss := suggestionFixture(t)
	_, loaded := buildLearnPrompt(nil, ss, "", map[string]bool{"trace": true, "clock": true}, Context, ReviewOptions{})
	check := func(s string) int { return len(checkSuggestions(json.RawMessage("["+s+"]"), loaded, ss)) }
	if check(adviceExample) != 1 {
		t.Fatal("no comparison")
	}
	if check(strings.Replace(adviceExample, "combine", "delete", 1)) != 0 {
		t.Fatal("invalid action")
	}
	for i := range ss {
		if ss[i].Name == "trace" {
			ss[i].Scope = "project"
		}
	}
	if check(adviceExample) != 0 {
		t.Fatal("external target")
	}
	for i := range ss {
		ss[i].Scope = "workspace"
	}
	arch := strings.Replace(adviceExample, "combine", "archive", 1)
	if check(arch) != 1 {
		t.Fatal("expected archive")
	}
	if check(strings.Replace(arch, "Scattered timing rules", "Bearer abcdefghijklmnopq", 1)) != 0 {
		t.Fatal("sensitive advice")
	}
	conflict := strings.Replace(arch, "fragmentation", "conflict", 1)
	if check(conflict) != 1 || check(strings.Replace(conflict, `,{"name":"clock","quote":"Record the timezone"}`, "", 1)) != 0 {
		t.Fatal("need evidence for both sides")
	}
	st := loaded["trace"]
	st.pages = &skillPages{}
	loaded["trace"] = st
	if check(arch) != 0 {
		t.Fatal("archive based on a partial read")
	}
	st.visible = "Other page"
	loaded["trace"] = st
	if check(adviceExample) != 0 {
		t.Fatal("unseen rule cited")
	}
	delete(loaded, "trace")
	if check(adviceExample) != 0 {
		t.Fatal("metadata-only match")
	}
	var tips []Suggestion
	p := &stubProvider{reply: `{"action":"skip","suggestions":[` + adviceExample + `]}`}
	prop, _, err := DistillWithOptions(t.Context(), p, provider.TurnRequest{}, ss, "trace and clock", Independent, ReviewOptions{OnSuggestions: func(s []Suggestion) { tips = s }})
	if err != nil || prop.Action != "skip" || prop.Suggestions != nil || len(tips) != 1 || len(p.reqs) != 1 {
		t.Fatal(err, tips)
	}
}

func TestRecheckRetainsDistinctQuestions(t *testing.T) {
	_, catalog := suggestionFixture(t)
	g := catalog[0]
	var previous []Suggestion
	for _, quote := range []string{"first", "second"} {
		previous = append(previous, Suggestion{Issue: "duplicate", Action: "revise", Target: g.Name, Before: quote, Refs: []GuideRef{{Name: g.Name, Scope: g.Scope, Revision: "previous", Evidence: quote}}})
	}
	var file *ReviewFile
	items, err := file.AfterMerge(previous, catalog, &ApplyResult{PreviousRevision: "previous", Revision: currentRevision(g), SkillPath: g.AbsPath})
	if err != nil || len(items) != 2 || items[0].ID() == items[1].ID() || items[0].Refs[0].Evidence != "" || previous[0].Refs[0].Evidence == "" {
		t.Fatal("lost distinct diagnostics or changed original", err, items)
	}
}
