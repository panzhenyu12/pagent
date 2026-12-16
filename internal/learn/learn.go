// Package learn implements the Tier-0 /learn curation engine described in
// docs/RSI_BLUEPRINT.md: distilling a session transcript or user-supplied
// troubleshooting notes into a structured SKILL.md plus a scrubbed abstract
// micro-regression pattern, with anti-bloat similarity/topic gates and
// credential leakage checks.
package learn

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

const (
	// SimilarityMergeThreshold flags new skills that heavily overlap an existing skill (Door 4).
	SimilarityMergeThreshold = 0.75
	// MaxActiveSkillsPerTopic warns when a topic namespace reaches its active cap (Door 4).
	MaxActiveSkillsPerTopic = 5

	maxTranscriptChars = 24_000
	maxSnippetRunes    = 800
	maxExistingBody    = 6_000
)

var (
	validSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,48}$`)
	secretRe    = regexp.MustCompile(`(?i)(sk-[a-z0-9_-]{16,}|AIza[0-9A-Za-z_-]{30,}|Bearer\s+[A-Za-z0-9._-]{16,}|-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|api[_-]?key\s*[:=]\s*["']?[A-Za-z0-9._-]{12,})`)
	urlRe       = regexp.MustCompile(`https?://[^\s"'<>]+`)
	ipv4Re      = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b`)
)

// LearnedCase stores ONLY an abstract failure/triage pattern (never raw logs,
// hostnames, IDs, or secrets) so learned skills can be regression-checked later.
type LearnedCase struct {
	Pattern           string   `json:"pattern"`
	VariablesRemoved  []string `json:"variables_removed,omitempty"`
	TriggerConditions []string `json:"trigger_conditions,omitempty"`
	Checklist         []string `json:"checklist,omitempty"`
}

// Proposal is the structured distillation returned by Propose before user approval.
type Proposal struct {
	Action       string       `json:"action"` // "create" | "merge" | "skip"
	SkillName    string       `json:"skill_name"`
	Topic        string       `json:"topic"`
	Description  string       `json:"description"`
	Summary      string       `json:"summary"`
	MarkdownBody string       `json:"markdown_body"`
	AbstractCase *LearnedCase `json:"abstract_case,omitempty"`
	SkipReason   string       `json:"skip_reason,omitempty"`

	// Deterministic gate annotations populated locally after model output.
	Warnings     []string `json:"warnings,omitempty"`
	SimilarSkill string   `json:"similar_skill,omitempty"`
	Similarity   float64  `json:"similarity,omitempty"`
}

// ApplyResult records the exact local files written after user confirmation.
type ApplyResult struct {
	SkillPath string
	CasePath  string
}

// DefaultDirs returns the default personal storage directories outside any git repo:
// ~/.config/pagent/skills and ~/.config/pagent/learned_cases (or overrideDir + sibling learned_cases).
func DefaultDirs(overrideSkillsDir string) (skillsDir string, learnedCasesDir string, err error) {
	if s := strings.TrimSpace(overrideSkillsDir); s != "" {
		abs, absErr := filepath.Abs(s)
		if absErr != nil {
			return "", "", fmt.Errorf("resolve learn dir %q: %w", s, absErr)
		}
		return abs, filepath.Join(filepath.Dir(abs), "learned_cases"), nil
	}
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		return "", "", fmt.Errorf("resolve user home dir: %w", homeErr)
	}
	base := filepath.Join(home, ".config", "pagent")
	return filepath.Join(base, "skills"), filepath.Join(base, "learned_cases"), nil
}

const learnSystemPrompt = `You are a senior engineering knowledge distiller for an AI coding agent ("pagent").
Your job is to distill reusable operational playbooks / debugging SOPs from the provided session history and/or user guidance into a crisp, high-signal SKILL.md.

Rules:
1. Return STRICT JSON matching the provided schema. No markdown fences or extra prose outside JSON.
2. action:
   - "merge" if an existing skill already covers the same domain/workflow (keep all still-valid rules from the existing skill and integrate the new learnings cleanly).
   - "create" if this is a distinct reusable workflow.
   - "skip" ONLY if there is genuinely no reusable procedure/pattern to save.
3. skill_name must be lowercase kebab-case matching ^[a-z0-9][a-z0-9-]{0,48}$ (e.g. "go-race-debugging").
4. topic must be a short lowercase category (e.g. "debugging", "testing", "ops", "frontend", "go").
5. description must be a SINGLE concise line clearly stating WHEN to invoke this skill (triggers, error codes, symptoms) — no newlines.
6. markdown_body should be crisp, actionable Markdown (starting with "# Title"): clear trigger conditions, ordered investigation/action steps, exact command/query syntax rules, and common pitfalls. Never include API keys, passwords, or bearer tokens.
7. abstract_case MUST contain ONLY an abstract, scrubbed regression pattern (pattern, variables_removed, trigger_conditions, checklist). NEVER include concrete run IDs, internal hostnames/IPs, secrets, or raw production log lines in abstract_case.`

var learnJSONSchema = &provider.JSONSchemaSpec{
	Name:   "pagent_learn_proposal",
	Strict: true,
	Schema: json.RawMessage(`{
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"action": {"type": "string", "enum": ["create", "merge", "skip"]},
			"skill_name": {"type": "string"},
			"topic": {"type": "string"},
			"description": {"type": "string"},
			"summary": {"type": "string"},
			"markdown_body": {"type": "string"},
			"skip_reason": {"type": "string"},
			"abstract_case": {
				"type": "object",
				"additionalProperties": false,
				"properties": {
					"pattern": {"type": "string"},
					"variables_removed": {"type": "array", "items": {"type": "string"}},
					"trigger_conditions": {"type": "array", "items": {"type": "string"}},
					"checklist": {"type": "array", "items": {"type": "string"}}
				},
				"required": ["pattern", "variables_removed", "trigger_conditions", "checklist"]
			}
		},
		"required": ["action", "skill_name", "topic", "description", "summary", "markdown_body", "skip_reason", "abstract_case"]
	}`),
}

// Propose distills a reusable Skill Proposal from the current session history
// and/or explicit user guidance, then runs deterministic anti-bloat and security checks.
func Propose(
	ctx context.Context,
	p provider.Provider,
	history []provider.Message,
	existing []skill.Skill,
	guidance string,
) (*Proposal, provider.NormalizedUsage, error) {
	if p == nil {
		return nil, provider.NormalizedUsage{}, fmt.Errorf("learn: provider must not be nil")
	}
	guidance = strings.TrimSpace(guidance)
	if len(history) == 0 && guidance == "" {
		return nil, provider.NormalizedUsage{}, fmt.Errorf("nothing to learn yet: run a conversation first, or pass notes via '/learn <topic/notes>'")
	}

	userPrompt := buildLearnPrompt(history, existing, guidance)
	resp, err := p.Complete(ctx, provider.TurnRequest{
		SystemPrompt:   learnSystemPrompt,
		Messages:       []provider.Message{{Role: provider.RoleUser, Content: userPrompt}},
		DisableToolUse: true,
		MaxTokens:      4096,
		JSONSchema:     learnJSONSchema,
	})
	if err != nil {
		return nil, provider.NormalizedUsage{}, fmt.Errorf("learn model call failed: %w", err)
	}

	prop, err := parseProposalJSON(resp.Text)
	if err != nil {
		return nil, resp.Usage, fmt.Errorf("parse learn proposal: %w", err)
	}

	if err := validateAndAnnotate(prop, existing); err != nil {
		return nil, resp.Usage, err
	}
	return prop, resp.Usage, nil
}

func buildLearnPrompt(history []provider.Message, existing []skill.Skill, guidance string) string {
	var b strings.Builder
	if guidance != "" {
		b.WriteString("## User Guidance / Notes to Distill\n")
		b.WriteString(guidance)
		b.WriteString("\n\n")
	}

	b.WriteString("## Existing Skills\n")
	if len(existing) == 0 {
		b.WriteString("(none)\n\n")
	} else {
		var matchHint string
		if guidance != "" {
			matchHint = strings.ToLower(guidance)
		}
		for _, s := range existing {
			fmt.Fprintf(&b, "- %s [topic=%s]: %s\n", s.Name, s.Topic, s.Description)
			// If user guidance explicitly names an existing skill, include its current body for clean merging.
			if matchHint != "" && strings.Contains(matchHint, strings.ToLower(s.Name)) && s.AbsPath != "" {
				if raw, err := os.ReadFile(s.AbsPath); err == nil {
					body := truncateRunes(string(raw), maxExistingBody)
					fmt.Fprintf(&b, "  <existing_content name=%q>\n%s\n  </existing_content>\n", s.Name, body)
				}
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("## Session Transcript\n")
	if len(history) == 0 {
		b.WriteString("(empty session; distill directly from User Guidance above)\n")
	} else {
		transcript := formatHistoryForLearn(history)
		b.WriteString(transcript)
	}
	return b.String()
}

func formatHistoryForLearn(history []provider.Message) string {
	var b strings.Builder
	for i, msg := range history {
		if b.Len() >= maxTranscriptChars {
			b.WriteString("\n...(earlier/later messages truncated for learn budget)...\n")
			break
		}
		switch msg.Role {
		case provider.RoleUser:
			fmt.Fprintf(&b, "[%d] USER: %s\n", i, truncateRunes(strings.TrimSpace(msg.Content), maxSnippetRunes))
		case provider.RoleAssistant:
			if txt := strings.TrimSpace(msg.Content); txt != "" {
				fmt.Fprintf(&b, "[%d] ASSISTANT: %s\n", i, truncateRunes(txt, maxSnippetRunes))
			}
			for _, tc := range msg.ToolCalls {
				fmt.Fprintf(&b, "  -> TOOL_CALL %s(%s)\n", tc.Name, truncateRunes(string(tc.Arguments), 300))
			}
		case provider.RoleTool:
			for _, tr := range msg.ToolResults {
				status := "ok"
				if tr.IsError {
					status = "err"
				}
				fmt.Fprintf(&b, "  <- TOOL_RESULT [%s/%s]: %s\n", tr.ToolName, status, truncateRunes(strings.TrimSpace(tr.Content), 400))
			}
		}
	}
	return b.String()
}

func parseProposalJSON(raw string) (*Proposal, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return nil, fmt.Errorf("empty model response")
	}
	// Strip optional markdown code fences if a relay gateway ignored JSONSchema.
	if strings.HasPrefix(cleaned, "```") {
		if idx := strings.Index(cleaned, "\n"); idx >= 0 {
			cleaned = cleaned[idx+1:]
		}
		if end := strings.LastIndex(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
		cleaned = strings.TrimSpace(cleaned)
	}
	start := strings.IndexByte(cleaned, '{')
	end := strings.LastIndexByte(cleaned, '}')
	if start >= 0 && end > start {
		cleaned = cleaned[start : end+1]
	}

	var prop Proposal
	if err := json.Unmarshal([]byte(cleaned), &prop); err != nil {
		return nil, fmt.Errorf("invalid JSON (%w): %.200s", err, cleaned)
	}
	return &prop, nil
}

func validateAndAnnotate(prop *Proposal, existing []skill.Skill) error {
	prop.Action = strings.ToLower(strings.TrimSpace(prop.Action))
	switch prop.Action {
	case "create", "merge", "skip":
	default:
		return fmt.Errorf("invalid proposal action %q (want create|merge|skip)", prop.Action)
	}
	if prop.Action == "skip" {
		if strings.TrimSpace(prop.SkipReason) == "" {
			prop.SkipReason = "no reusable procedure detected"
		}
		return nil
	}

	prop.SkillName = strings.ToLower(strings.TrimSpace(prop.SkillName))
	if !validSlugRe.MatchString(prop.SkillName) {
		return fmt.Errorf("invalid skill_name %q (must match ^[a-z0-9][a-z0-9-]{0,48}$)", prop.SkillName)
	}

	prop.Topic = sanitizeTopic(prop.Topic)
	prop.Description = singleLine(prop.Description)
	if prop.Description == "" {
		return fmt.Errorf("proposal description must not be empty")
	}
	prop.MarkdownBody = strings.TrimSpace(prop.MarkdownBody)
	if prop.MarkdownBody == "" {
		return fmt.Errorf("proposal markdown_body must not be empty")
	}

	// Normalize empty abstract_case to nil.
	if prop.AbstractCase != nil && strings.TrimSpace(prop.AbstractCase.Pattern) == "" && len(prop.AbstractCase.Checklist) == 0 {
		prop.AbstractCase = nil
	}

	// Gate 1 (Door 2): Secret check + deterministic scrubbing of URLs/IPs in AbstractCase.
	if prop.AbstractCase != nil {
		if abstractCaseContainsSecret(prop.AbstractCase) {
			prop.AbstractCase = nil
			prop.Warnings = append(prop.Warnings, "secret pattern detected in abstract_case; abstract_case was stripped and will not be saved")
		} else {
			scrubAbstractCase(prop.AbstractCase)
		}
	}
	if secretRe.MatchString(prop.MarkdownBody) || secretRe.MatchString(prop.Description) {
		prop.Warnings = append(prop.Warnings, "possible credential/token pattern detected in skill body; please review before saving")
	}

	// Check if an existing skill already has the exact same name -> auto-mark as merge.
	existsByName := false
	topicCount := 0
	for _, s := range existing {
		if s.Name == prop.SkillName {
			existsByName = true
		}
		if prop.Topic != "" && strings.EqualFold(strings.TrimSpace(s.Topic), prop.Topic) && s.Name != prop.SkillName {
			topicCount++
		}
	}
	if existsByName && prop.Action == "create" {
		prop.Action = "merge"
	}

	// Gate 2 (Door 4): Topic cap warning (>=5 active skills in same topic).
	if prop.Action == "create" && prop.Topic != "" && topicCount >= MaxActiveSkillsPerTopic {
		prop.Warnings = append(prop.Warnings, fmt.Sprintf("topic %q already has %d active skills (limit %d); consider merging or archiving an older skill", prop.Topic, topicCount, MaxActiveSkillsPerTopic))
	}

	// Gate 3 (Door 4): Lightweight zero-dependency similarity check (>0.75 warns to merge).
	if prop.Action == "create" && len(existing) > 0 {
		candText := prop.Description + "\n" + prop.MarkdownBody
		bestName := ""
		bestSim := 0.0
		for _, s := range existing {
			refText := s.Description
			if s.AbsPath != "" {
				if raw, err := os.ReadFile(s.AbsPath); err == nil {
					refText += "\n" + string(raw)
				}
			}
			sim := textCosineSimilarity(candText, refText)
			if sim > bestSim {
				bestSim = sim
				bestName = s.Name
			}
		}
		if bestSim > SimilarityMergeThreshold {
			prop.SimilarSkill = bestName
			prop.Similarity = math.Round(bestSim*100) / 100
			prop.Warnings = append(prop.Warnings, fmt.Sprintf("high similarity (%.2f) with existing skill %q; consider merging instead of creating a duplicate", bestSim, bestName))
		}
	}

	return nil
}

// Apply writes the approved proposal to <skillsDir>/<skill_name>/SKILL.md and
// optionally <learnedCasesDir>/<skill_name>.json (only if AbstractCase is clean).
func Apply(skillsDir, learnedCasesDir string, prop *Proposal) (*ApplyResult, error) {
	if prop == nil {
		return nil, fmt.Errorf("proposal must not be nil")
	}
	if prop.Action == "skip" {
		return &ApplyResult{}, nil
	}
	if !validSlugRe.MatchString(prop.SkillName) {
		return nil, fmt.Errorf("invalid skill_name %q", prop.SkillName)
	}
	if strings.TrimSpace(skillsDir) == "" {
		return nil, fmt.Errorf("skillsDir must not be empty")
	}

	skillDir := filepath.Join(skillsDir, prop.SkillName)
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		return nil, fmt.Errorf("create skill dir: %w", err)
	}

	var md strings.Builder
	md.WriteString("---\n")
	fmt.Fprintf(&md, "name: %s\n", prop.SkillName)
	fmt.Fprintf(&md, "description: %s\n", yamlSingleLineQuote(singleLine(prop.Description)))
	if prop.Topic != "" {
		fmt.Fprintf(&md, "topic: %s\n", prop.Topic)
	}
	fmt.Fprintf(&md, "updated_at: %s\n", time.Now().UTC().Format(time.RFC3339))
	md.WriteString("---\n\n")
	md.WriteString(strings.TrimSpace(prop.MarkdownBody))
	md.WriteString("\n")

	skillPath := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(md.String()), 0o600); err != nil {
		return nil, fmt.Errorf("write SKILL.md: %w", err)
	}

	res := &ApplyResult{SkillPath: skillPath}
	if prop.AbstractCase != nil && strings.TrimSpace(learnedCasesDir) != "" && !abstractCaseContainsSecret(prop.AbstractCase) {
		if err := os.MkdirAll(learnedCasesDir, 0o700); err != nil {
			return res, fmt.Errorf("create learned_cases dir: %w", err)
		}
		caseRecord := struct {
			SkillName string       `json:"skill_name"`
			Topic     string       `json:"topic,omitempty"`
			UpdatedAt string       `json:"updated_at"`
			Case      *LearnedCase `json:"case"`
		}{
			SkillName: prop.SkillName,
			Topic:     prop.Topic,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Case:      prop.AbstractCase,
		}
		raw, err := json.MarshalIndent(caseRecord, "", "  ")
		if err != nil {
			return res, fmt.Errorf("marshal learned case: %w", err)
		}
		casePath := filepath.Join(learnedCasesDir, prop.SkillName+".json")
		if err := os.WriteFile(casePath, append(raw, '\n'), 0o600); err != nil {
			return res, fmt.Errorf("write learned case: %w", err)
		}
		res.CasePath = casePath
	}

	return res, nil
}

// FormatPreview produces a concise, human-readable preview of a Learn Proposal.
func FormatPreview(prop *Proposal, targetSkillPath string) string {
	if prop == nil {
		return "(empty proposal)"
	}
	if prop.Action == "skip" {
		return fmt.Sprintf("Skipped /learn: %s", prop.SkipReason)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Action  : %s\n", strings.ToUpper(prop.Action))
	fmt.Fprintf(&b, "Skill   : %s", prop.SkillName)
	if prop.Topic != "" {
		fmt.Fprintf(&b, "  [topic: %s]", prop.Topic)
	}
	b.WriteByte('\n')
	if targetSkillPath != "" {
		fmt.Fprintf(&b, "Target  : %s\n", targetSkillPath)
	}
	fmt.Fprintf(&b, "Trigger : %s\n", prop.Description)
	if strings.TrimSpace(prop.Summary) != "" {
		fmt.Fprintf(&b, "Summary : %s\n", strings.TrimSpace(prop.Summary))
	}
	for _, w := range prop.Warnings {
		fmt.Fprintf(&b, "⚠ Warn  : %s\n", w)
	}
	b.WriteString("\n--- SKILL.md Preview ---\n")
	lines := strings.Split(prop.MarkdownBody, "\n")
	maxLines := 14
	if len(lines) > maxLines {
		b.WriteString(strings.Join(lines[:maxLines], "\n"))
		fmt.Fprintf(&b, "\n... (+%d more line(s))", len(lines)-maxLines)
	} else {
		b.WriteString(prop.MarkdownBody)
	}
	if prop.AbstractCase != nil {
		fmt.Fprintf(&b, "\n\n--- Abstract Regression Pattern ---\nPattern : %s", prop.AbstractCase.Pattern)
		if len(prop.AbstractCase.Checklist) > 0 {
			fmt.Fprintf(&b, "\nChecks  : %d item(s)", len(prop.AbstractCase.Checklist))
		}
	}
	return b.String()
}

func abstractCaseContainsSecret(c *LearnedCase) bool {
	if c == nil {
		return false
	}
	if secretRe.MatchString(c.Pattern) {
		return true
	}
	for _, s := range c.TriggerConditions {
		if secretRe.MatchString(s) {
			return true
		}
	}
	for _, s := range c.Checklist {
		if secretRe.MatchString(s) {
			return true
		}
	}
	for _, s := range c.VariablesRemoved {
		if secretRe.MatchString(s) {
			return true
		}
	}
	return false
}

func scrubAbstractCase(c *LearnedCase) {
	if c == nil {
		return
	}
	scrub := func(s string) string {
		s = urlRe.ReplaceAllString(s, "<URL>")
		s = ipv4Re.ReplaceAllString(s, "<IP_ADDR>")
		return s
	}
	c.Pattern = scrub(c.Pattern)
	for i := range c.TriggerConditions {
		c.TriggerConditions[i] = scrub(c.TriggerConditions[i])
	}
	for i := range c.Checklist {
		c.Checklist[i] = scrub(c.Checklist[i])
	}
}

func sanitizeTopic(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if unicode.IsSpace(r) {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-_")
}

func singleLine(s string) string {
	fields := strings.Fields(strings.ReplaceAll(s, "\r", " "))
	return strings.Join(fields, " ")
}

func yamlSingleLineQuote(s string) string {
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

// textCosineSimilarity computes zero-dependency cosine similarity over mixed
// word tokens and CJK character bigrams so both English and Chinese skills match reliably.
func textCosineSimilarity(a, b string) float64 {
	va := featureVector(a)
	vb := featureVector(b)
	if len(va) == 0 || len(vb) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for k, x := range va {
		normA += x * x
		if y, ok := vb[k]; ok {
			dot += x * y
		}
	}
	for _, y := range vb {
		normB += y * y
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func featureVector(s string) map[string]float64 {
	vec := make(map[string]float64)
	lower := strings.ToLower(s)
	var word []rune
	var cjk []rune

	flushWord := func() {
		if len(word) >= 2 {
			vec["w:"+string(word)]++
		}
		word = word[:0]
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			vec["c:"+string(cjk)]++
		} else if len(cjk) >= 2 {
			for i := 0; i < len(cjk)-1; i++ {
				vec["c:"+string(cjk[i:i+2])]++
			}
		}
		cjk = cjk[:0]
	}

	for _, r := range lower {
		switch {
		case unicode.In(r, unicode.Han):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return vec
}

// SortedUniqueSkills merges multiple discovered skill slices, preserving earlier
// slices on name collision and returning a deterministically sorted slice.
func SortedUniqueSkills(groups ...[]skill.Skill) []skill.Skill {
	seen := make(map[string]struct{})
	var out []skill.Skill
	for _, g := range groups {
		for _, s := range g {
			if _, dup := seen[s.Name]; dup {
				continue
			}
			seen[s.Name] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}
