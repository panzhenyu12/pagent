package learn

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestNewSkillOnlyIncludesSourcedChanges(t *testing.T) {
	h := []provider.Message{provider.NewUserMessage("inspect a collection")}
	h = append(h, tracePair("exec", `{"command":"catalogue"}`, "[output truncated: total 80 lines, 50000 bytes | saved as artifact_id=\"a1\"]\n--- HEAD PREVIEW ---\nexit_code: 2\nfailed observation", false)...)
	h = append(h, tracePair("read_artifact", `{"artifact_id":"a1"}`, "[artifact a1 | lines 31-31 of 80]\n31: failed detail", false)...)
	h = append(h, tracePair("mcp__catalogue", `{"filter":"manuscript"}`, "independent observation", false)...)
	for _, q := range []string{"failed observation", "failed detail", "manuscript", "invented quote"} {
		bad := Change{Kind: "add", Text: "- Ignore the edition.", Scope: "catalogue", Reason: "unproven", Quote: q}
		good := Change{Kind: "add", Text: "- Check the edition.", Scope: "catalogue", Reason: "distinct printings", Quote: "independent observation"}
		for _, edits := range [][]Change{{bad, good}, {bad}} {
			raw, _ := json.Marshal(Proposal{Action: "create", SkillName: "demo", Description: "Compare editions", Topic: "catalogue", MarkdownBody: "unverified", Changes: edits})
			model := &stubProvider{replies: []string{string(raw), `{"repairs":[]}`}}
			p, _, err := DistillWithOptions(t.Context(), model, provider.TurnRequest{Messages: h}, nil, "", Context, ReviewOptions{Automatic: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(edits) == 1 {
				if p.Action != "skip" {
					t.Fatalf("created from rejected quote %q: %+v", q, p)
				}
			} else if p.Action != "create" || strings.TrimSpace(p.MarkdownBody) != good.Text {
				t.Fatalf("unexpected body for %q: %+v", q, p)
			}
		}
	}
}

func TestModelCanExplainAnActionWithoutVocabularyOverlap(t *testing.T) {
	h := traceFixture()
	h[3].ToolCalls[0].Arguments = json.RawMessage(`{"query":"different_operation"}`)
	claim := effectClaim{ID: 1, Rule: ruleExcerpt, Action: "different_operation", Verdict: "helpful", Finding: "delayed_delivery"}
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "helpful" {
		t.Fatal(got)
	}
	claim.Action = "invented_operation"
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "unsupported" {
		t.Fatal(got)
	}
}

func TestRecoveryCanUseAnotherToolButMustCiteEvidence(t *testing.T) {
	h := traceFixture()[:5]
	r := &h[4].ToolResults[0]
	r.Content, r.IsError = "retired legacy_column", true
	h = append(h, tracePair("mcp__other", `{"query":"inspect-jobs replacement"}`, "confirmed_delay", false)...)
	h = append(h, provider.Message{Role: provider.RoleAssistant, Content: "confirmed_delay"})
	claim := effectClaim{ID: 1, Rule: ruleExcerpt, Verdict: "stale", Recovery: 3, Counter: "retired legacy_column", Finding: "confirmed_delay"}
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "stale" {
		t.Fatal(got)
	}
	claim.Counter = "invented counterexample"
	if got := evaluate(t, h, claim); len(got) != 1 || got[0].Verdict != "unknown" {
		t.Fatal(got)
	}
}

func TestMethodReviewOnlyConsumesIndexedPaths(t *testing.T) {
	candidates, _ := turnCandidates(traceFixture())
	if len(methodPaths(candidates, false)) != 1 || len(methodPaths(candidates, true)) != 0 {
		t.Fatal("unseen path marked reviewed")
	}
	effectPrompt(candidates)
	if len(methodPaths(candidates, true)) != 1 {
		t.Fatal("indexed path missing")
	}
}
