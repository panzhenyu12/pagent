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
	replies []string
	reqs    []provider.TurnRequest
	lastReq provider.TurnRequest
}

func (s *stubProvider) Name() string  { return "stub" }
func (s *stubProvider) Model() string { return "stub-1" }
func (s *stubProvider) Complete(_ context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	s.lastReq = req
	s.reqs = append(s.reqs, req)
	reply := s.reply
	if len(s.replies) > 0 {
		idx := len(s.reqs) - 1
		if idx >= len(s.replies) {
			idx = len(s.replies) - 1
		}
		reply = s.replies[idx]
	}
	return provider.TurnResponse{
		Text:  reply,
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
	if p.lastReq.JSONSchema != nil || !p.lastReq.DisableToolUse {
		t.Fatalf("expected DisableToolUse=true and JSONSchema=nil (raw-markdown tagged protocol) on learn call")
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

func TestPropose_LoadsExistingBodyFromHistoryReadSkillAndComputesDiff(t *testing.T) {
	tmp := t.TempDir()
	skillPath := filepath.Join(tmp, "SKILL.md")
	oldContent := strings.Join([]string{
		"---",
		"name: ops-triage",
		"description: \"Diagnose production ops alerts\"",
		"topic: ops",
		"---",
		"",
		"# Ops Triage",
		"1. Check dashboard UID abc12345.",
		"2. Check service-a logs.",
		"3. Check service-b logs.",
		"4. Check db pool.",
		"5. Check redis latency.",
		"6. Check dns resolver.",
		"7. Check disk usage.",
		"8. Check inode count.",
		"9. Check tcp time_wait.",
		"10. Check tls expiry.",
		"11. Check queue depth.",
		"12. Check worker restarts.",
		"13. Check gc pause.",
		"14. Check heap profile.",
		"15. Verify fix.",
	}, "\n")
	if err := os.WriteFile(skillPath, []byte(oldContent), 0o600); err != nil {
		t.Fatal(err)
	}

	existing := []skill.Skill{{
		Name:        "ops-triage",
		Topic:       "ops",
		Description: "Diagnose production ops alerts",
		AbsPath:     skillPath,
	}}
	// Empty guidance, but history called read_skill("ops-triage") -> must auto-load existing content!
	history := []provider.Message{
		{Role: provider.RoleUser, Content: "please check alert 99"},
		{
			Role: provider.RoleAssistant,
			ToolCalls: []provider.ToolCall{{
				ID:        "c1",
				Name:      "read_skill",
				Arguments: json.RawMessage(`{"name":"ops-triage"}`),
			}},
		},
	}

	// Simulate a bad shrink merge (drops 13 lines) to verify shrink-guard warning & diff preview.
	p := &stubProvider{
		reply: `{
			"action": "merge",
			"skill_name": "ops-triage",
			"topic": "ops",
			"description": "Diagnose production ops alerts",
			"summary": "Added batch triage tip.",
			"markdown_body": "# Ops Triage\n1. Check dashboard UID abc12345.\n2. Batch triage first.\n3. Verify fix.",
			"skip_reason": "",
			"abstract_case": {"pattern":"batch triage","variables_removed":[],"trigger_conditions":[],"checklist":["batch first"]}
		}`,
	}

	prop, _, err := Propose(context.Background(), p, history, existing, "")
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("expected single pass when existing body was auto-loaded, got %d calls", len(p.reqs))
	}
	if !strings.Contains(p.lastReq.Messages[0].Content, `<existing_content name="ops-triage">`) {
		t.Fatalf("expected prompt to include existing SKILL.md body")
	}
	if !strings.Contains(p.lastReq.Messages[0].Content, "abc12345") {
		t.Fatalf("expected existing operational constant to be passed in prompt")
	}
	if prop.ExistingLines != 16 || prop.NewLines != 4 || prop.LinesRemoved < 10 {
		t.Fatalf("unexpected diff stats: existing=%d new=%d added=%d removed=%d",
			prop.ExistingLines, prop.NewLines, prop.LinesAdded, prop.LinesRemoved)
	}
	if !strings.Contains(strings.Join(prop.Warnings, "\n"), "review diff preview") {
		t.Fatalf("expected shrink-guard warning, got warnings: %v", prop.Warnings)
	}
	preview := FormatPreview(prop, skillPath)
	if !strings.Contains(preview, "Diff Preview") || !strings.Contains(preview, "+ 2. Batch triage first.") {
		t.Fatalf("expected diff preview in FormatPreview, got:\n%s", preview)
	}
}

func TestPropose_SecondPassMergeWhenExistingBodyWasNotInFirstPass(t *testing.T) {
	tmp := t.TempDir()
	skillPath := filepath.Join(tmp, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("---\nname: zzz-playbook\ndescription: \"Completely unrelated words\"\n---\n\n# ZZZ\n- Keep rule alpha.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	existing := []skill.Skill{{
		Name:        "zzz-playbook",
		Topic:       "ops",
		Description: "Completely unrelated words",
		AbsPath:     skillPath,
	}}
	p := &stubProvider{
		replies: []string{
			// Pass 1 picks zzz-playbook without having seen its body.
			`{"action":"merge","skill_name":"zzz-playbook","topic":"ops","description":"Updated","summary":"pass1","markdown_body":"# ZZZ\n- Only new rule beta.","skip_reason":"","abstract_case":{"pattern":"","variables_removed":[],"trigger_conditions":[],"checklist":[]}}`,
			// Pass 2 receives <existing_content> and preserves both alpha and beta.
			`{"action":"merge","skill_name":"zzz-playbook","topic":"ops","description":"Updated","summary":"pass2","markdown_body":"# ZZZ\n- Keep rule alpha.\n- New rule beta.","skip_reason":"","abstract_case":{"pattern":"","variables_removed":[],"trigger_conditions":[],"checklist":[]}}`,
		},
	}

	prop, usage, err := Propose(context.Background(), p, nil, existing, "save new rule beta")
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("expected 2-pass merge retry when pass 1 missed existing body, got %d calls", len(p.reqs))
	}
	if !strings.Contains(p.reqs[1].Messages[0].Content, `<existing_content name="zzz-playbook">`) {
		t.Fatalf("expected pass 2 prompt to inject existing SKILL.md content")
	}
	if !strings.Contains(prop.MarkdownBody, "Keep rule alpha.") || !strings.Contains(prop.MarkdownBody, "New rule beta.") {
		t.Fatalf("expected pass 2 lossless merge result, got:\n%s", prop.MarkdownBody)
	}
	if usage.Output != 160 {
		t.Fatalf("expected combined usage output=160 across 2 passes, got %+v", usage)
	}
}

func TestProposeAndApply_StripsDuplicateFrontmatter(t *testing.T) {
	tmp := t.TempDir()
	skillPath := filepath.Join(tmp, "existing", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("---\nname: dup-check\ndescription: \"Old\"\ntopic: ops\n---\n\n# Old Body\n- Rule 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	existing := []skill.Skill{{
		Name:        "dup-check",
		Topic:       "ops",
		Description: "Old",
		AbsPath:     skillPath,
	}}
	// Model erroneously echoes YAML frontmatter inside markdown_body.
	p := &stubProvider{
		reply: `{
			"action": "merge",
			"skill_name": "dup-check",
			"topic": "ops",
			"description": "Updated",
			"summary": "Merged rule 2",
			"markdown_body": "---\nname: dup-check\ndescription: \"Old\"\ntopic: ops\n---\n\n# Old Body\n- Rule 1\n- Rule 2",
			"skip_reason": "",
			"abstract_case": {"pattern":"","variables_removed":[],"trigger_conditions":[],"checklist":[]}
		}`,
	}

	prop, _, err := Propose(context.Background(), p, nil, existing, "merge into dup-check")
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	// Prompt injection must NOT pass the old YAML frontmatter inside <existing_content>.
	if strings.Contains(p.lastReq.Messages[0].Content, "description: \"Old\"") {
		t.Fatalf("expected <existing_content> to strip YAML frontmatter")
	}
	if strings.HasPrefix(prop.MarkdownBody, "---") {
		t.Fatalf("expected proposal MarkdownBody to strip leading frontmatter, got:\n%s", prop.MarkdownBody)
	}

	res, err := Apply(filepath.Join(tmp, "out_skills"), filepath.Join(tmp, "out_cases"), prop)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	written, err := os.ReadFile(res.SkillPath)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(written), "\n---\n"); count != 1 {
		t.Fatalf("expected exactly 1 YAML frontmatter closing delimiter, got %d:\n%s", count, string(written))
	}
}

func TestPropose_TaggedRawMarkdownWithUnescapedQuotesAndLogQL(t *testing.T) {
	// Reproduces the exact DeepSeek failure mode: Markdown full of unescaped quotes,
	// double-encoded JSON logs, regex backslashes, and JS fetch snippets.
	rawReply := `<learn_meta>
{"action":"create","skill_name":"gateway-5xx-debug","topic":"ops","description":"Use when nginx/Loki alerts fire on 5xx for LLM gateway paths.","summary":"Captured 5xx relay triage playbook.","skip_reason":""}
</learn_meta>
<learn_markdown>
# Gateway 5xx Debug

1. Query Loki with unescaped quotes and backslashes:
` + "```" + `logql
{service_name="api-gateway"} |= "http-err" != "200," |~ "<[45][0-9]{2}"
` + "```" + `
2. Double-encoded JSON line example: ` + "`{\\\"status\\\":502,\\\"error\\\":\\\"upstream \\\\\\\"reset\\\\\\\"\\\"}`" + `
3. JS fetch loop:
` + "```js" + `
const res = await fetch("/api/v1/debug?beta=true");
if (!res.ok) throw new Error("http " + res.status);
` + "```" + `
</learn_markdown>
<learn_case>
{"pattern":"gateway 5xx triage via access logs and upstream error matching","variables_removed":["hostnames","paths"],"trigger_conditions":["5xx alert on relay path"],"checklist":["filter 5xx in access log","match upstream error"]}
</learn_case>`

	p := &stubProvider{reply: rawReply}
	prop, _, err := Propose(context.Background(), p, nil, nil, "save 5xx playbook")
	if err != nil {
		t.Fatalf("Propose failed on tagged raw-markdown response: %v", err)
	}
	if prop.SkillName != "gateway-5xx-debug" || prop.Action != "create" {
		t.Fatalf("unexpected proposal: %+v", prop)
	}
	if !strings.Contains(prop.MarkdownBody, `|= "http-err" != "200,"`) || !strings.Contains(prop.MarkdownBody, `{\"status\":502`) {
		t.Fatalf("expected raw quotes/backslashes preserved verbatim in MarkdownBody, got:\n%s", prop.MarkdownBody)
	}
	if prop.AbstractCase == nil || len(prop.AbstractCase.Checklist) != 2 {
		t.Fatalf("expected abstract_case parsed cleanly, got %+v", prop.AbstractCase)
	}
}

func TestPropose_FormatRepairRetryAndBrokenCaseGracefulDegrade(t *testing.T) {
	p := &stubProvider{
		replies: []string{
			// Attempt 1: broken JSON (unescaped quote inside markdown_body).
			`{"action":"create","skill_name":"retry-skill","topic":"ops","description":"Test","summary":"Test","markdown_body":"line with "unescaped" quotes"}`,
			// Attempt 2: valid tagged blocks, with malformed <learn_case> that should degrade gracefully.
			`<learn_meta>
{"action":"create","skill_name":"retry-skill","topic":"ops","description":"Use when testing retry.","summary":"Recovered via tagged format.","skip_reason":""}
</learn_meta>
<learn_markdown>
# Retry Skill

Works even with "quotes" and \backslashes\.
</learn_markdown>
<learn_case>
{broken json here
</learn_case>`,
		},
	}

	prop, usage, err := Propose(context.Background(), p, nil, nil, "remember retry skill")
	if err != nil {
		t.Fatalf("Propose should have recovered via format-repair retry, got error: %v", err)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("expected 2 calls (initial + 1 format repair), got %d", len(p.reqs))
	}
	if !strings.Contains(p.reqs[1].Messages[0].Content, "Format Repair Reminder") {
		t.Fatalf("expected retry prompt to contain Format Repair Reminder")
	}
	if prop.SkillName != "retry-skill" || !strings.Contains(prop.MarkdownBody, `with "quotes"`) {
		t.Fatalf("unexpected repaired proposal: %+v", prop)
	}
	if prop.AbstractCase != nil {
		t.Fatalf("expected broken <learn_case> to degrade to nil, got %+v", prop.AbstractCase)
	}
	if !strings.Contains(strings.Join(prop.Warnings, "\n"), "abstract_case JSON could not be parsed") {
		t.Fatalf("expected warning for malformed abstract_case, got %v", prop.Warnings)
	}
	if usage.Output != 160 {
		t.Fatalf("expected combined usage output=160 across retry, got %+v", usage)
	}
}
