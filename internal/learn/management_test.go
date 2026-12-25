package learn

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestManagementPreservesSourcesAndVerifiesBothVersions(t *testing.T) {
	root := t.TempDir()
	target := saveVersion(t, root, "", initial(), 1)
	source := saveVersion(t, root, "", &Proposal{Action: "create", SkillName: "clock", Description: "Event timing", MarkdownBody: "- Record the timezone."}, 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ss {
		ss[i].Scope = "workspace"
	}
	const pick = `{"inspect":["trace","clock"]}`
	const combine = `{"action":"combine","target":"trace","summary":"Compare timestamps together","edits":[{"source":"clock","before":"- Check UTC timestamps.","after":"- Check UTC timestamps and record the timezone.","quote":"Record the timezone"}]}`
	req := provider.TurnRequest{SystemPrompt: "steady prefix", Tools: []provider.ToolSpec{{Name: "example"}}, Messages: []provider.Message{provider.NewUserMessage("current turn")}, ThinkingLevel: provider.ThinkingMedium}
	plan := func(reply string) (*Proposal, error) {
		p := &stubProvider{replies: []string{pick, reply}}
		prop, _, err := PlanManagement(t.Context(), p, req, Context, ss, root, "", "Review related methods")
		if len(p.reqs) != 2 {
			t.Fatal("unexpected model calls")
		}
		for _, r := range p.reqs {
			if !reflect.DeepEqual(req.Messages, r.Messages[:1]) || r.SystemPrompt != req.SystemPrompt || r.ThinkingLevel != req.ThinkingLevel || !reflect.DeepEqual(req.Tools, r.Tools) {
				t.Fatal("prefix or settings changed")
			}
		}
		return prop, err
	}
	original := readVersion(t, source.SkillPath)
	beforeTarget := readVersion(t, target.SkillPath)
	bad := strings.Replace(combine, "Record the timezone", "fabricated source", 1)
	if _, err = plan(bad); err == nil {
		t.Fatal("accepted fabricated source")
	}
	prop, err := plan(combine)
	if err != nil || prop.Action != "combine" || readVersion(t, target.SkillPath) != beforeTarget {
		t.Fatal(err, prop)
	}
	if err = os.WriteFile(source.SkillPath, []byte(original+"\nManual update"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Apply(root, "", prop); err == nil {
		t.Fatal("stale source accepted")
	}
	prop, err = plan(combine)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", prop, 2)
	if !strings.Contains(readVersion(t, target.SkillPath), "record the timezone") || !strings.Contains(readVersion(t, source.SkillPath), "Manual update") {
		t.Fatal("lost merged content or original")
	}
	archive := `{"action":"archive","target":"clock","summary":"Superseded","quote":"Record the timezone"}`
	prop, err = plan(archive)
	if err != nil || prop.Action != "disable" {
		t.Fatal(err, prop)
	}
	saveVersion(t, root, "", prop, 3)
	restore, err := PlanRestore(root, "", "clock", 2)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", restore, 4)
	if !strings.Contains(readVersion(t, source.SkillPath), "Manual update") {
		t.Fatal("lost direct edit")
	}
	for i := range ss {
		ss[i].Scope = "shared"
	}
	if _, err = plan(archive); err == nil {
		t.Fatal("shared guide targeted by private management")
	}
}

func TestGroupLookupBeforeRouting(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	saveVersion(t, root, "", &Proposal{Action: "create", SkillName: "clock", Description: "Compare calendars", MarkdownBody: "- Record the timezone."}, 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	p := &stubProvider{replies: []string{initialTask, `{"inspect":["trace","clock"]}`, `{"proposals":[],"skip_reason":"already covered"}`, noGaps}}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage("review findings")}}
	ps, _, err := DistillBatch(t.Context(), p, req, ss, "", Context, ReviewOptions{})
	if err != nil || len(p.reqs) != 4 || ps[0].Action != "skip" {
		t.Fatal(err, len(p.reqs))
	}
	s := p.reqs[2].Messages[1].Content
	if !strings.Contains(s, "Record the timezone") || !strings.Contains(s, "Check UTC timestamps") || !strings.Contains(s, stripFrontmatter(skill.Guide)) {
		t.Fatal("missing selected guides")
	}
}
