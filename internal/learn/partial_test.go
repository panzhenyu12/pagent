package learn

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const localPairs = `[{"kind":"repeated","link":"job-alpha","action":"inspect job-alpha old","observation":"column unavailable","next_action":"retry job-alpha old","check":"column unavailable"},
{"kind":"improved","link":"job-alpha","action":"retry job-alpha old","observation":"column unavailable","next_action":"inspect job-alpha current","check":"two attempt IDs","skill_name":"trace","rule":"Use attempt ID for all retries."}]`

func partialFixture(t *testing.T) ([]provider.Message, []skill.Skill, string) {
	t.Helper()
	root := t.TempDir()
	p := initial()
	p.MarkdownBody = before + "\n\n- Verify queue timestamps in UTC.\n- Preserve original offsets."
	first := saveVersion(t, root, "", p, 1)
	ss, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	h := []provider.Message{provider.NewUserMessage("check queue")}
	h = append(h, tracePair("read_skill", `{"name":"trace"}`, "# Revision: "+first.Revision+"\n"+p.MarkdownBody, false)...)
	h = append(h, tracePair("exec", `{"command":"inspect job-alpha old"}`, "exit_code: 1\ncolumn unavailable", false)...)
	h = append(h, tracePair("exec", `{"command":"retry job-alpha old"}`, "exit_code: 1\ncolumn unavailable", false)...)
	h = append(h, tracePair("exec", `{"command":"inspect job-alpha current"}`, "exit_code: 0\n"+proof+"\nqueue clock reported UTC", false)...)
	return h, ss, root
}

func TestInterruptedRevisionsAndLocalDecisions(t *testing.T) {
	h, ss, root := partialFixture(t)
	old := readVersion(t, ss[0].AbsPath)
	combine := Change{Kind: "consolidate", Target: "- Check UTC timestamps.", Also: "- Verify queue timestamps in UTC.", Text: "- Check queue timestamps in UTC.", Scope: "queue", Quote: "queue clock reported UTC"}
	failed := correction
	failed.Target = "- Preserve original offsets."
	failed.Quote, failed.Reason = "column unavailable", "pitfall"
	p := Proposal{Action: "merge", SkillName: "trace", Changes: []Change{correction, combine, failed}}
	batch, _ := json.Marshal(proposalBatch{Proposals: []json.RawMessage{asJSON(t, p)}, Local: json.RawMessage(localPairs), Effects: json.RawMessage(`[{"id":1,"verdict":"helpful"}]`)})
	const review = `{"repairs":[{"id":1,"decision":"revise","text":"Check job IDs across retries.","quote":"@source","scope":"queue"},{"id":2,"decision":"keep"}]}`
	m := &stubProvider{replies: []string{initialTask, string(batch), review, noGaps}}
	var local []LocalDecision
	opts := ReviewOptions{Automatic: true, Interrupted: true, ReviewChanges: true, OnLocal: func(ds []LocalDecision) { local = ds }, OnEffects: func([]Effect, []MethodPath) { t.Fatal("credited interrupted task") }}
	ps, _, err := DistillBatch(t.Context(), m, provider.TurnRequest{Messages: h, ThinkingLevel: provider.ThinkingMedium}, ss, "trace", Context, opts)
	if err != nil || len(ps) != 1 || len(m.reqs) != 4 {
		t.Fatal(err, len(ps), len(m.reqs))
	}
	got := ps[0]
	if got.Blocked != "" || got.MarkdownBody != "# Queue\n- Check job IDs across retries.\n- Check queue timestamps in UTC.\n- Preserve original offsets." || len(got.Changes) != 2 || got.Changes[0].Kind != "correct" || got.Changes[1].Kind != "consolidate" || got.Local != nil {
		t.Fatal(got)
	}
	if readVersion(t, ss[0].AbsPath) != old || !reflect.DeepEqual(m.reqs[1].Messages[:len(h)], h) || m.reqs[1].ThinkingLevel != provider.ThinkingMedium || len(m.reqs[2].Messages) != 1 {
		t.Fatal("changed source, prefix, thinking or compact audit")
	}
	if len(local) != 2 || local[0].Step != 2 || local[0].Next != 3 || local[0].Skill != "" || local[1].Skill != "trace" || local[1].Next != 4 || local[1].Rule == "" {
		t.Fatal(local)
	}
	f, _ := NewFeedback(root, root, skill.NewCatalog(ss))
	for range 2 {
		if _, err := f.RecordLocal("private session", local); err != nil {
			t.Fatal(err)
		}
	}
	f, _ = NewFeedback(root, root, skill.NewCatalog(ss))
	stats, _ := f.Report("")
	one, _ := f.Report("trace")
	line, _ := f.Timeline("")
	if !strings.Contains(stats, "local improvements 1 · repeated errors 1") || !strings.Contains(one, "local improvements 1 · repeated errors 0") || strings.Count(line, "incomplete") != 2 || len(f.Methods()) > 0 {
		t.Fatal(stats, one, line)
	}
	raw := readVersion(t, filepath.Join(f.dir, "usage.json"))
	for _, s := range []string{"private session", "job-alpha", "column unavailable", "attempt ID", proof} {
		if strings.Contains(raw, s) {
			t.Fatal("leaked excerpt")
		}
	}
	saveVersion(t, root, "", got, 2)
	restore, err := PlanRestore(root, "", "trace", 1)
	if err != nil {
		t.Fatal(err)
	}
	saveVersion(t, root, "", restore, 3)
	if readVersion(t, ss[0].AbsPath) != old {
		t.Fatal("rollback")
	}
}

func asJSON(t *testing.T, p Proposal) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPartialRepairKeepsVerifiedSourceWhenScopeMissing(t *testing.T) {
	h, ss, _ := partialFixture(t)
	edit := correction
	edit.Scope = ""
	raw := asJSON(t, Proposal{Action: "merge", SkillName: "trace", Changes: []Change{edit}})
	for _, quote := range []string{"@source", proof, "queue clock reported UTC"} {
		review := `{"repairs":[{"id":1,"decision":"revise","text":"Check job IDs across retries.","quote":"` + quote + `","scope":"queue"}]}`
		m := &stubProvider{replies: []string{string(raw), review}}
		got, _, err := DistillWithOptions(t.Context(), m, provider.TurnRequest{Messages: h}, ss, "trace", Context, ReviewOptions{Interrupted: true, ReviewChanges: true})
		if err != nil || len(m.reqs) != 2 || len(m.reqs[1].Messages) != 1 {
			t.Fatal("expected a compact repair", err)
		}
		want := quote != "queue clock reported UTC"
		if (got.Action == "merge" && got.Blocked == "" && len(got.Changes) == 1 && got.Changes[0].Scope == "queue") != want {
			t.Fatal(quote, got)
		}
	}
}

func TestPartialNoUnreviewedReplacement(t *testing.T) {
	h, ss, _ := partialFixture(t)
	for _, tc := range []string{"review disabled", "claim completion", "ambiguous proof", "earlier turn", "intervening rule", "unread target", "reviewer overclaims", "source switch", "repeat within result", "no support"} {
		t.Run(tc, func(t *testing.T) {
			edit := correction
			history := append([]provider.Message(nil), h...)
			review := keepOne
			switch tc {
			case "claim completion":
				edit.Text = "- Task completed"
			case "ambiguous proof":
				history = append(history, tracePair("logs", "{}", proof, false)...)
			case "earlier turn":
				history = append(history, provider.NewUserMessage("another queue"))
				history = append(history, tracePair("logs", "{}", "unrelated result", false)...)
			case "intervening rule":
				edit.Kind = "consolidate"
				edit.Also = "- Verify queue timestamps in UTC."
			case "unread target":
				edit.Target = "- Invented line"
			case "reviewer overclaims":
				review = `{"repairs":[{"id":1,"decision":"revise","text":"All tests passed","scope":"queue","quote":"@source"}]}`
			case "source switch":
				history = append(history, tracePair("logs", "{}", "unrelated result", false)...)
				review = `{"repairs":[{"id":1,"decision":"revise","text":"Compare retry timestamps","quote":"unrelated result","scope":"queue"}]}`
			case "repeat within result":
				edit.Quote = "distinctive repeated phrase"
				history = append(history, tracePair("logs", "{}", "distinctive repeated phrase: yes; distinctive repeated phrase: no", false)...)
			case "no support":
				review = `{"repairs":[{"id":1,"decision":"drop"}]}`
			}
			raw := asJSON(t, Proposal{Action: "merge", SkillName: "trace", Changes: []Change{edit}})
			m := &stubProvider{replies: []string{string(raw), review}}
			got, _, err := DistillWithOptions(t.Context(), m, provider.TurnRequest{Messages: history}, ss, "trace", Context, ReviewOptions{StepLimited: true, ReviewChanges: tc != "review disabled"})
			if err != nil || got.Action != "skip" && got.Blocked == "" {
				t.Fatal(err, got)
			}
		})
	}
}

func TestPartialDecisionEvidence(t *testing.T) {
	h, ss, _ := partialFixture(t)
	o := ReviewOptions{StepLimited: true, observations: stepObservations(h, 0)}
	var pairs []json.RawMessage
	json.Unmarshal([]byte(localPairs), &pairs)
	good := string(pairs[1])
	for _, raw := range []string{
		strings.Replace(good, "job-alpha", "unrelated", 1),
		strings.Replace(good, "two attempt IDs", "runtime reminder", 1),
		strings.Replace(good, "two attempt IDs", "job-alpha current", 1),
		strings.Replace(good, "column unavailable", "invented result", 1),
		strings.Replace(good, "retry job-alpha old", "inspect job-alpha current", 1),
		strings.Replace(string(pairs[0]), "repeated", "improved", 1),
	} {
		if got := o.localDecisions(h, ss, nil, []byte("["+raw+"]")); len(got) != 0 {
			t.Fatal(got)
		}
	}
	invalid := strings.Replace(good, "Use attempt ID for all retries.", "unseen method", 1)
	if got := o.localDecisions(h, ss, nil, []byte("["+invalid+"]")); len(got) != 1 || got[0].Skill != "" {
		t.Fatal("false attribution", got)
	}
}

func TestLocalConflictingPairAndEcho(t *testing.T) {
	h, ss, _ := partialFixture(t)
	o := ReviewOptions{Interrupted: true, observations: stepObservations(h, 0)}
	var claims []json.RawMessage
	json.Unmarshal([]byte(localPairs), &claims)
	a, b := string(claims[0]), string(claims[1])
	dispute := strings.Replace(b, "improved", "repeated", 1)
	for _, raw := range []string{a + "," + b + "," + dispute, dispute + "," + a + "," + b} {
		got := o.localDecisions(h, ss, nil, []byte("["+raw+"]"))
		if len(got) != 1 || got[0].Kind != "repeated" || got[0].Step != 2 {
			t.Fatal(got)
		}
	}
	h[0].Content = "I already saw two attempt IDs"
	if got := o.localDecisions(h, ss, nil, []byte(localPairs)); len(got) != 1 || got[0].Kind != "repeated" {
		t.Fatal("credited user echo", got)
	}
}

func TestLocalNumericalChangeAndShortIdentifier(t *testing.T) {
	const raw = `[{"kind":"improved","action":"read abc report","observation":"abc: page missing","next_action":"read abc report","check":"report available","link":"abc","step":1,"next":2}]`
	for _, tc := range []struct {
		args string
		want int
	}{
		{`{"query":"read abc report","page":1}`, 1},
		{`{"query":"read abc report","page":9}`, 0},
		{`{"query":"read abc report","page":9,"skill_use":"ignored"}`, 0},
		{`{"query":"read abc report","page":1,"other":"report available"}`, 0},
	} {
		h := []provider.Message{provider.NewUserMessage("trace")}
		h = append(h, tracePair("lookup", `{"query":"read abc report","page":9}`, "abc: page missing", true)...)
		h = append(h, tracePair("lookup", tc.args, "report available", false)...)
		o := ReviewOptions{observations: stepObservations(h, 0)}
		if got := o.localDecisions(h, nil, nil, []byte(raw)); len(got) != tc.want {
			t.Fatal(tc.args, got)
		}
	}
	c := localClaim{Link: "job-alpha", Action: "job-alpha", NextAction: "job-alpha"}
	if c.linked(stepObservation{args: "job-alpha", text: "job-alpha"}, stepObservation{args: "job-alphabet"}) {
		t.Fatal("partial identifier")
	}
}

func TestPartialExceptionAndCheckpointPrivacy(t *testing.T) {
	h, ss, root := partialFixture(t)
	change := Change{Kind: "exception", Target: correction.Target, Text: "- Match job IDs.", Scope: "reports", Quote: proof}
	raw := asJSON(t, Proposal{Action: "merge", SkillName: "trace", Changes: []Change{change}})
	m := &stubProvider{replies: []string{string(raw), keepOne}}
	p, _, err := DistillWithOptions(t.Context(), m, provider.TurnRequest{Messages: h}, ss, "trace", Context, ReviewOptions{StepLimited: true, ReviewChanges: true})
	if err != nil || !strings.Contains(p.MarkdownBody, "- Exception (reports) — Match job IDs.") {
		t.Fatal(err, p)
	}
	file, err := NewReviewFile(root, root, "test")
	if err != nil {
		t.Fatal(err)
	}
	p.Local = json.RawMessage(localPairs)
	if err = file.Save(&Review{State: "pending", Mode: Context, Digest: "id", Candidate: p}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readVersion(t, file.path), "job-alpha") {
		t.Fatal("checkpoint contains raw local observation")
	}
	if _, err = parseProposalResponse(`{"local":"private excerpt","action":}`); err == nil || strings.Contains(err.Error(), "private excerpt") {
		t.Fatal(err)
	}
}
