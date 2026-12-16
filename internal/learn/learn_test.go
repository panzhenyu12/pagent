package learn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

type stubProvider struct {
	reply   string
	lastReq provider.TurnRequest
}

func (s *stubProvider) Name() string  { return "stub" }
func (s *stubProvider) Model() string { return "stub-1" }
func (s *stubProvider) Complete(_ context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	s.lastReq = req
	return provider.TurnResponse{
		Text:  s.reply,
		Usage: provider.NormalizedUsage{UncachedInput: 120, Output: 80},
	}, nil
}

func TestProposeAndApply_EndToEndWithRoundTripDiscover(t *testing.T) {
	p := &stubProvider{
		reply: "```json\n" + `{
			"action": "create",
			"skill_name": "go-race-debug",
			"topic": "debugging",
			"description": "Use when diagnosing Go data races under go test -race.",
			"summary": "Captured race debugging checklist.",
			"markdown_body": "# Go Race Debug\n\n1. Run go test -race -count=1 ./...\n2. Guard shared slices with sync.Mutex.",
			"skip_reason": "",
			"abstract_case": {
				"pattern": "concurrent slice append without mutex triggers race detector",
				"variables_removed": ["repo_name", "test_name"],
				"trigger_conditions": ["go_test_race_warning"],
				"checklist": ["reproduce with -race -count=1", "protect shared state with mutex"]
			}
		}` + "\n```",
	}

	prop, usage, err := Propose(context.Background(), p, nil, nil, "remember how to fix go race errors")
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	if p.lastReq.JSONSchema == nil || !p.lastReq.DisableToolUse {
		t.Fatalf("expected JSONSchema + DisableToolUse on learn call")
	}
	if usage.Output != 80 {
		t.Fatalf("expected usage propagated, got %+v", usage)
	}
	if prop.SkillName != "go-race-debug" || prop.Action != "create" {
		t.Fatalf("unexpected proposal: %+v", prop)
	}

	tmp := t.TempDir()
	skillsDir := filepath.Join(tmp, "skills")
	casesDir := filepath.Join(tmp, "learned_cases")
	res, err := Apply(skillsDir, casesDir, prop)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if res.SkillPath == "" || res.CasePath == "" {
		t.Fatalf("expected both skill and case paths, got %+v", res)
	}

	// Verify skill.Discover reads the generated SKILL.md cleanly.
	discovered, err := skill.Discover(tmp, "skills")
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(discovered) != 1 || discovered[0].Name != "go-race-debug" || discovered[0].Topic != "debugging" {
		t.Fatalf("unexpected discovered skills: %+v", discovered)
	}

	// Verify learned case JSON is valid.
	rawCase, err := os.ReadFile(res.CasePath)
	if err != nil {
		t.Fatalf("read case file: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawCase, &decoded); err != nil {
		t.Fatalf("unmarshal case file: %v", err)
	}
}

func TestPropose_RejectsPathTraversalSlug(t *testing.T) {
	p := &stubProvider{
		reply: `{"action":"create","skill_name":"../../evil","topic":"ops","description":"bad","summary":"bad","markdown_body":"# Bad","skip_reason":"","abstract_case":{"pattern":"","variables_removed":[],"trigger_conditions":[],"checklist":[]}}`,
	}
	if _, _, err := Propose(context.Background(), p, nil, nil, "notes"); err == nil {
		t.Fatal("expected path traversal skill_name to be rejected")
	}
}

func TestPropose_SimilarityAndTopicCapWarnings(t *testing.T) {
	tmp := t.TempDir()
	existingPath := filepath.Join(tmp, "SKILL.md")
	body := "# Debug Loki\n\n1. Query api-gateway logs with |= \"http-err\".\n2. Check nginx 499 timeout."
	if err := os.WriteFile(existingPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	var existing []skill.Skill
	existing = append(existing, skill.Skill{
		Name:        "loki-debug",
		Topic:       "debugging",
		Description: "Use when querying Loki logs for http-err and nginx 499 timeout.",
		AbsPath:     existingPath,
	})
	for i := 0; i < 4; i++ {
		existing = append(existing, skill.Skill{
			Name:        "debug-other-" + string(rune('a'+i)),
			Topic:       "debugging",
			Description: "Unrelated topic placeholder.",
		})
	}

	p := &stubProvider{
		reply: `{
			"action": "create",
			"skill_name": "loki-debug-v2",
			"topic": "debugging",
			"description": "Use when querying Loki logs for http-err and nginx 499 timeout.",
			"summary": "Duplicate skill test",
			"markdown_body": "# Debug Loki\n\n1. Query api-gateway logs with |= \"http-err\".\n2. Check nginx 499 timeout.",
			"skip_reason": "",
			"abstract_case": {"pattern":"timeout","variables_removed":[],"trigger_conditions":[],"checklist":[]}
		}`,
	}

	prop, _, err := Propose(context.Background(), p, nil, existing, "loki notes")
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	if prop.SimilarSkill != "loki-debug" || prop.Similarity <= SimilarityMergeThreshold {
		t.Fatalf("expected high similarity warning against loki-debug, got similar=%q sim=%.2f", prop.SimilarSkill, prop.Similarity)
	}
	joined := strings.Join(prop.Warnings, "\n")
	if !strings.Contains(joined, "high similarity") || !strings.Contains(joined, "limit 5") {
		t.Fatalf("expected both similarity and topic cap warnings, got: %v", prop.Warnings)
	}
}

func TestPropose_StripsSecretsFromAbstractCase(t *testing.T) {
	p := &stubProvider{
		reply: `{
			"action": "create",
			"skill_name": "auth-check",
			"topic": "ops",
			"description": "Check auth failures.",
			"summary": "Auth SOP",
			"markdown_body": "# Auth\nUse env var, never hardcode keys.",
			"skip_reason": "",
			"abstract_case": {
				"pattern": "token sk-1234567890abcdefghijklmnop failed",
				"variables_removed": [],
				"trigger_conditions": [],
				"checklist": []
			}
		}`,
	}

	prop, _, err := Propose(context.Background(), p, nil, nil, "auth notes")
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	if prop.AbstractCase != nil {
		t.Fatalf("expected AbstractCase with secret to be stripped, got %+v", prop.AbstractCase)
	}
	if !strings.Contains(strings.Join(prop.Warnings, " "), "secret pattern") {
		t.Fatalf("expected secret warning, got %v", prop.Warnings)
	}
}

func TestPropose_EmptyInputReturnsError(t *testing.T) {
	p := &stubProvider{}
	if _, _, err := Propose(context.Background(), p, nil, nil, "   "); err == nil {
		t.Fatal("expected error when both history and guidance are empty")
	}
}
