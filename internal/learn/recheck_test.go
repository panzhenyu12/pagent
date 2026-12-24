package learn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

func TestBatchPreservesVerifiedEditsAndRepairsOnlyFailures(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		ready       int
	}{
		{"fixed", `{"repairs":[{"id":4,"text":"- Check delivery order.","scope":"delivery","reason":"late delivery","quote":"late deliveries observed"},{"id":2,"text":"- overwrite trusted","scope":"delivery","reason":"bad","quote":"late deliveries observed"}]}`, 6},
		{"unsupported", `{"repairs":[{"id":4,"text":"- Fake rule","scope":"any","reason":"guess","quote":"unmatched quote"}]}`, 5},
		{"duplicate IDs", `{"repairs":[{"id":4,"text":"- Fake rule","scope":"any","reason":"guess","quote":"late deliveries observed"},{"id":4}]}`, 5},
		{"bad format", "malformed", 5},
		{"abstain", `{"repairs":[]}`, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			saveVersion(t, root, "", initial(), 1)
			skills, err := skill.Discover(".", root)
			if err != nil {
				t.Fatal(err)
			}
			var edits []Change
			for i := 1; i <= 6; i++ {
				edits = append(edits, Change{Kind: "add", Text: fmt.Sprintf("- method %d", i), Scope: "delivery", Reason: "case", Quote: proof})
			}
			edits[3].Quote = correction.Target
			raw, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: edits, AbstractCase: &LearnedCase{Pattern: "unverified"}})
			stub := &stubProvider{replies: []string{string(raw), tc.reply}}
			req := provider.TurnRequest{SystemPrompt: "stable", ThinkingLevel: provider.ThinkingHigh, Messages: []provider.Message{
				provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "e", Name: "logs"}}}, provider.NewToolResultsMessage([]provider.ToolResult{{CallID: "e", ToolName: "logs", Content: proof + "; late deliveries observed"}}),
			}}
			file, _ := NewReviewFile(root, root, "batch")
			opts := ReviewOptions{Automatic: true, OnPartial: func(p *Proposal, u provider.NormalizedUsage) error {
				if len(stub.reqs) != 1 || u.Output != 80 || len(p.Changes) != 5 || !strings.Contains(p.MarkdownBody, "method 6") || strings.Contains(p.MarkdownBody, "method 4") {
					t.Fatal("incomplete first pass")
				}
				return file.Save(&Review{Mode: Context, Digest: "test", State: "pending", Candidate: p})
			}}
			p, u, err := DistillWithOptions(t.Context(), stub, req, skills, "trace", Context, opts)
			if err != nil || len(stub.reqs) != 2 || u.Output != 160 {
				t.Fatal(err, len(stub.reqs), u)
			}
			second := stub.reqs[1]
			if second.ThinkingLevel != req.ThinkingLevel || second.SystemPrompt != req.SystemPrompt || len(second.Messages) != 3 || strings.Contains(second.Messages[2].Content, "method 2") || !strings.Contains(second.Messages[2].Content, "method 4") {
				t.Fatal("incorrect repair request")
			}
			if p.Blocked != "" || len(p.Changes) != tc.ready || len(p.notes) != tc.ready || len(p.Checks) != 6 || p.AbstractCase != nil || !strings.Contains(p.MarkdownBody, "method 2") || strings.Contains(p.MarkdownBody, "Fake rule") || strings.Contains(p.MarkdownBody, "overwrite trusted") {
				t.Fatal("unsafe proposal", p.CheckSummary())
			}
			interim, err := file.Load()
			if err != nil || len(interim.Candidate.Changes) != 5 {
				t.Fatal("lost partial", err)
			}
			if err = file.Save(&Review{Mode: Context, Digest: "test", State: "pending", Candidate: p}); err != nil {
				t.Fatal(err)
			}
			final, err := file.Load()
			if err != nil || !strings.Contains(FormatPreview(final.Candidate, ""), fmt.Sprintf("%d/6 ready", tc.ready)) {
				t.Fatal("lost review summary", err)
			}
			saved := saveVersion(t, root, "", final.Candidate, 2)
			body := readVersion(t, saved.SkillPath)
			if strings.Contains(body, "method 4") || !strings.Contains(body, "method 6") || strings.Contains(body, "Check delivery order") != (tc.ready == 6) {
				t.Fatal("applied wrong changes")
			}
		})
	}
}

func TestBatchQuarantinesContestedTargets(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	another := correction
	another.Text = "- Use an alternative."
	p := patchProposal(t, root, Context, true, correction, another, Change{Kind: "add", Scope: "queue", Reason: "observed", Text: "- Check arrivals.", Quote: proof})
	if p.MarkdownBody != before+"\n\n- Check arrivals." || len(p.Changes) != 1 || p.Blocked != "" {
		t.Fatal(p)
	}
}

func TestRecheckSavedConflict(t *testing.T) {
	root := t.TempDir()
	first := saveVersion(t, root, "", initial(), 1)
	unsupported := correction
	unsupported.Quote = "incorrect quote"
	blocked := patchProposal(t, root, Context, true, unsupported)
	if blocked.Blocked == "" {
		t.Fatal("expected conflict")
	}
	file, _ := NewReviewFile(root, root, "history")
	if err := file.Save(&Review{Mode: Context, Digest: "test", State: "conflict", Candidate: blocked}); err != nil {
		t.Fatal(err)
	}
	saved, err := file.Load()
	if err != nil {
		t.Fatal(err)
	}
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	stub := &stubProvider{reply: "```json\n" + `{"repairs":[{"id":1,"text":"- Track stable jobs.","scope":"queue","reason":"retry changes attempt ID","quote":"a single job emitted two attempt IDs"}]}` + "\n```"}
	opts := ReviewOptions{Recheck: saved.Candidate, Target: "trace"}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage(proof)}}
	p, _, err := DistillWithOptions(t.Context(), stub, req, skills, "", Context, opts)
	if err != nil || len(stub.reqs) != 1 || p.Blocked != "" || len(p.Checks) != 1 || p.Checks[0].State != "repaired" {
		t.Fatal(p, err)
	}
	saveVersion(t, root, "", p, 2)
	if !strings.Contains(readVersion(t, first.SkillPath), "Track stable jobs") {
		t.Fatal("lost revision")
	}
	if _, _, err := DistillWithOptions(t.Context(), stub, req, skills, "", Context, opts); err == nil || len(stub.reqs) != 1 {
		t.Fatal("sent a stale recheck")
	}
}

type failedRepair struct {
	*stubProvider
	failure error
}

func (p *failedRepair) Complete(_ context.Context, r provider.TurnRequest) (provider.TurnResponse, error) {
	p.reqs = append(p.reqs, r)
	if len(p.reqs) == 1 && p.reply != "" {
		return provider.TurnResponse{Text: p.reply}, nil
	}
	return provider.TurnResponse{StopReason: provider.StopMaxTokens}, p.failure
}

func TestRepairFailureAndEligibility(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	skills, err := skill.Discover(".", root)
	if err != nil {
		t.Fatal(err)
	}
	unsupported := correction
	unsupported.Quote = "wrong quote"
	rejected := patchProposal(t, root, Context, true, unsupported)
	if !rejected.CanRetry() {
		t.Fatal("missing retry")
	}
	contested := patchProposal(t, root, Context, true, correction, correction)
	if contested.CanRetry() {
		t.Fatal("retry offered for competing edits")
	}
	req := provider.TurnRequest{Messages: []provider.Message{provider.NewUserMessage(proof)}}
	for _, failure := range []error{errors.New("rate limit"), nil} {
		want := failure
		if want == nil {
			want = ErrTruncated
		}
		p := &failedRepair{&stubProvider{}, failure}
		_, _, err = DistillWithOptions(t.Context(), p, req, skills, "", Independent, ReviewOptions{Target: "trace", Recheck: rejected})
		if !errors.Is(err, want) || len(p.reqs) != 1 || p.reqs[0].SystemPrompt != "" {
			t.Fatalf("recheck: %v", err)
		}
		for _, partial := range []bool{false, true} {
			edits := []Change{unsupported}
			if partial {
				edits = append(edits, Change{Kind: "add", Scope: "queue", Reason: "observed", Text: "- Verify job order.", Quote: proof})
			}
			raw, _ := json.Marshal(Proposal{Action: "merge", SkillName: "trace", Changes: edits})
			p = &failedRepair{&stubProvider{reply: string(raw)}, failure}
			prop, _, err := DistillWithOptions(t.Context(), p, req, skills, "trace", Context, ReviewOptions{})
			if !partial && !errors.Is(err, want) {
				t.Fatalf("lost error: %v", err)
			}
			if partial && (err != nil || prop == nil || len(prop.Warnings) == 0 || len(prop.Changes) != 1) {
				t.Fatalf("partial: %+v %v", prop, err)
			}
		}
	}
}

func TestRestoreInitialAndAdditionalPages(t *testing.T) {
	pages := &skillPages{parts: []string{"one", "two", "three", "four", "five", "six"}}
	var edits []Change
	for _, part := range pages.parts {
		edits = append(edits, Change{Target: part})
	}
	if _, err := pages.restoreTargets(edits); err != nil || !pages.includes("five") || pages.includes("six") {
		t.Fatal(err, pages.seen)
	}
}
