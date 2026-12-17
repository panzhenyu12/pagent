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

	maxTranscriptChars     = 24_000
	maxSnippetRunes        = 800
	maxExistingBody        = 16_000
	maxExistingBodiesTotal = 24_000
	maxDiffPreviewLines    = 18
	existingMatchMinSim    = 0.15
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

	// Merge diff metadata populated locally when targeting an existing SKILL.md.
	ExistingLines int      `json:"-"`
	NewLines      int      `json:"-"`
	LinesAdded    int      `json:"-"`
	LinesRemoved  int      `json:"-"`
	DiffPreview   []string `json:"-"`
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

OUTPUT FORMAT (STRICT — put raw unescaped Markdown inside <learn_markdown>, NEVER escape Markdown inside JSON):
<learn_meta>
{"action":"create","skill_name":"kebab-case","topic":"ops","description":"single line trigger","summary":"one line summary","skip_reason":""}
</learn_meta>
<learn_markdown>
# Title

Raw, unescaped Markdown body here (code blocks, quotes, backslashes, LogQL, JSON snippets are all fine as-is).
Do NOT include YAML frontmatter (--- ... ---). Leave empty if action is "skip".
</learn_markdown>
<learn_case>
{"pattern":"abstract domain-neutral pattern","variables_removed":["..."],"trigger_conditions":["..."],"checklist":["..."]}
</learn_case>

Rules:
1. Emit ONLY the three tagged blocks above (<learn_meta>, <learn_markdown>, <learn_case>). Keep <learn_meta> and <learn_case> as small, valid JSON objects; keep <learn_markdown> as plain unescaped Markdown.
2. action:
   - "merge" if an existing skill already covers the same domain/workflow.
   - "create" if this is a distinct reusable workflow.
   - "skip" ONLY if there is genuinely no reusable procedure/pattern to save.
3. INCREMENTAL MERGE RULE (CRITICAL when action="merge"):
   - Treat <existing_content> as the authoritative base playbook.
   - PRESERVE all existing sections, playbooks, query/syntax rules, code pointers, and operational constants from <existing_content> that are still valid — even if they were NOT used in the current session.
   - Only ADD new findings, REFINE outdated steps, PRUNE rules directly proven obsolete by this session, or reorganize cleanly without losing still-valid prior knowledge.
   - NEVER replace concrete operational constants already present in <existing_content> (such as dashboard/datasource UIDs, service names, hostnames, API paths, or query snippets) with vague placeholders like "<uid>" or "{<labels>}".
4. skill_name must be lowercase kebab-case matching ^[a-z0-9][a-z0-9-]{0,48}$ (e.g. "go-race-debugging").
5. topic must be a short lowercase category (e.g. "debugging", "testing", "ops", "frontend", "go").
6. description must be a SINGLE concise line clearly stating WHEN to invoke this skill (triggers, error codes, symptoms) — no newlines.
7. PRIVACY BOUNDARY — SKILL.md vs abstract_case:
   - <learn_markdown> is saved ONLY to the user's private local ~/.config/pagent/skills/ directory (never committed to git). It SHOULD keep actionable operational details needed for troubleshooting (endpoints, service names, datasource UIDs, query rules, source file/line mappings), while STRICTLY excluding credentials (API keys, passwords, cookies, bearer/session tokens, private keys).
   - <learn_case> is saved separately for future cross-domain evaluation and MUST be strictly scrubbed: NEVER include concrete run IDs, session IDs, internal hostnames/IPs, URLs, datasource UIDs, service names, secrets, or raw production log lines in <learn_case>.
8. EXPERIENCE STRATIFICATION & ANTI-DOGMA (prevent premature over-fitting / tunnel vision):
   - Separate **Fact Maps** (API paths, log stream names, timezones, query syntax, source file locations, tool pitfalls) from **Candidate Playbooks / Hypotheses** (past root-cause patterns).
   - Never frame a single past incident's root cause as an exclusive universal rule; pair every candidate playbook with the primary evidence to verify first and when NOT to apply it, because codebases and models continuously change.`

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

	userPrompt, includedBodies := buildLearnPrompt(history, existing, guidance, nil)
	prop, totalUsage, err := completeAndParseProposal(ctx, p, userPrompt)
	if err != nil {
		return nil, totalUsage, err
	}

	// Safety net: if the proposal targets an existing skill whose full SKILL.md body
	// was NOT included in pass 1, run a targeted pass 2 with the full existing content
	// injected so merge never overwrites/forgets historical sections.
	targetName := strings.ToLower(strings.TrimSpace(prop.SkillName))
	if strings.ToLower(strings.TrimSpace(prop.Action)) != "skip" && targetName != "" && !includedBodies[targetName] {
		if targetSkill, ok := findSkillByName(existing, targetName); ok && targetSkill.AbsPath != "" {
			forceInclude := map[string]bool{targetSkill.Name: true}
			retryPrompt, _ := buildLearnPrompt(history, existing, guidance, forceInclude)
			retryPrompt += fmt.Sprintf("\n\n## Merge Target Instruction\nYou selected existing skill %q. Perform a lossless incremental merge with <existing_content name=%q> above, preserving all still-valid sections and operational constants.\n", targetSkill.Name, targetSkill.Name)
			retryProp, retryUsage, retryErr := completeAndParseProposal(ctx, p, retryPrompt)
			totalUsage = addUsage(totalUsage, retryUsage)
			if retryErr == nil && retryProp != nil {
				prop = retryProp
			}
		}
	}

	if err := validateAndAnnotate(prop, existing); err != nil {
		return nil, totalUsage, err
	}
	return prop, totalUsage, nil
}

func completeAndParseProposal(ctx context.Context, p provider.Provider, userPrompt string) (*Proposal, provider.NormalizedUsage, error) {
	resp, err := p.Complete(ctx, provider.TurnRequest{
		SystemPrompt:   learnSystemPrompt,
		Messages:       []provider.Message{{Role: provider.RoleUser, Content: userPrompt}},
		DisableToolUse: true,
		MaxTokens:      8192,
	})
	if err != nil {
		return nil, provider.NormalizedUsage{}, fmt.Errorf("learn model call failed: %w", err)
	}
	totalUsage := resp.Usage

	prop, parseErr := parseProposalResponse(resp.Text)
	if parseErr == nil {
		return prop, totalUsage, nil
	}

	// One automatic format-repair retry when a weak/relay model returns malformed output.
	repairPrompt := userPrompt + fmt.Sprintf(
		"\n\n## Format Repair Reminder\nYour previous output could not be parsed (%v). Respond ONLY with the three blocks <learn_meta>{small JSON}</learn_meta>, <learn_markdown>raw unescaped Markdown</learn_markdown>, and <learn_case>{small JSON}</learn_case>. Do NOT put Markdown inside JSON.\n",
		parseErr,
	)
	retryResp, retryErr := p.Complete(ctx, provider.TurnRequest{
		SystemPrompt:   learnSystemPrompt,
		Messages:       []provider.Message{{Role: provider.RoleUser, Content: repairPrompt}},
		DisableToolUse: true,
		MaxTokens:      8192,
	})
	if retryErr != nil {
		return nil, totalUsage, fmt.Errorf("parse learn proposal: %w (retry call failed: %v)", parseErr, retryErr)
	}
	totalUsage = addUsage(totalUsage, retryResp.Usage)
	prop, retryParseErr := parseProposalResponse(retryResp.Text)
	if retryParseErr != nil {
		return nil, totalUsage, fmt.Errorf("parse learn proposal: %w", retryParseErr)
	}
	return prop, totalUsage, nil
}

func buildLearnPrompt(history []provider.Message, existing []skill.Skill, guidance string, forceInclude map[string]bool) (string, map[string]bool) {
	transcript := ""
	if len(history) > 0 {
		transcript = formatHistoryForLearn(history)
	}
	included := selectExistingSkillsToLoad(history, existing, guidance, transcript, forceInclude)

	var b strings.Builder
	if guidance != "" {
		b.WriteString("## User Guidance / Notes to Distill\n")
		b.WriteString(guidance)
		b.WriteString("\n\n")
	}

	b.WriteString("## Existing Skills\n")
	loaded := make(map[string]bool)
	if len(existing) == 0 {
		b.WriteString("(none)\n\n")
	} else {
		totalBodyRunes := 0
		for _, s := range existing {
			fmt.Fprintf(&b, "- %s [topic=%s]: %s\n", s.Name, s.Topic, s.Description)
			if !included[s.Name] || s.AbsPath == "" {
				continue
			}
			raw, err := os.ReadFile(s.AbsPath)
			if err != nil {
				continue
			}
			budget := maxExistingBody
			if rem := maxExistingBodiesTotal - totalBodyRunes; rem < budget {
				budget = rem
			}
			if budget <= 0 {
				continue
			}
			body := truncateRunes(stripFrontmatter(string(raw)), budget)
			totalBodyRunes += len([]rune(body))
			loaded[s.Name] = true
			fmt.Fprintf(&b, "  <existing_content name=%q>\n%s\n  </existing_content>\n", s.Name, body)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Session Transcript\n")
	if transcript == "" {
		b.WriteString("(empty session; distill directly from User Guidance above)\n")
	} else {
		b.WriteString(transcript)
	}
	return b.String(), loaded
}

// selectExistingSkillsToLoad chooses which existing SKILL.md bodies to inject into
// the distillation prompt: (1) explicitly forced targets, (2) skills mentioned in
// guidance or referenced in session messages/tool calls (e.g. read_skill), and
// (3) up to 2 highest-similarity skills above existingMatchMinSim.
func selectExistingSkillsToLoad(
	history []provider.Message,
	existing []skill.Skill,
	guidance string,
	transcript string,
	forceInclude map[string]bool,
) map[string]bool {
	selected := make(map[string]bool)
	for name, ok := range forceInclude {
		if ok {
			selected[name] = true
		}
	}
	if len(existing) == 0 {
		return selected
	}

	lowerGuidance := strings.ToLower(guidance)
	lowerRefBlob := buildHistoryReferenceBlob(history)

	type scored struct {
		name string
		sim  float64
	}
	var candidates []scored
	queryText := strings.TrimSpace(guidance + "\n" + transcript)

	for _, s := range existing {
		if s.AbsPath == "" || selected[s.Name] {
			continue
		}
		lowerName := strings.ToLower(s.Name)
		if (lowerGuidance != "" && strings.Contains(lowerGuidance, lowerName)) ||
			(lowerRefBlob != "" && (strings.Contains(lowerRefBlob, lowerName) ||
				(s.RelPath != "" && strings.Contains(lowerRefBlob, strings.ToLower(s.RelPath))))) {
			selected[s.Name] = true
			continue
		}
		if queryText != "" {
			refMeta := s.Name + " " + s.Topic + " " + s.Description
			if sim := textCosineSimilarity(queryText, refMeta); sim >= existingMatchMinSim {
				candidates = append(candidates, scored{name: s.Name, sim: sim})
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].sim == candidates[j].sim {
			return candidates[i].name < candidates[j].name
		}
		return candidates[i].sim > candidates[j].sim
	})
	const maxAutoSimSkills = 2
	for i := 0; i < len(candidates) && i < maxAutoSimSkills; i++ {
		selected[candidates[i].name] = true
	}
	return selected
}

func buildHistoryReferenceBlob(history []provider.Message) string {
	if len(history) == 0 {
		return ""
	}
	var b strings.Builder
	for _, msg := range history {
		if msg.Content != "" {
			b.WriteString(msg.Content)
			b.WriteByte('\n')
		}
		for _, tc := range msg.ToolCalls {
			b.WriteString(tc.Name)
			b.WriteByte(' ')
			b.Write(tc.Arguments)
			b.WriteByte('\n')
		}
	}
	return strings.ToLower(b.String())
}

func findSkillByName(existing []skill.Skill, name string) (skill.Skill, bool) {
	for _, s := range existing {
		if strings.EqualFold(s.Name, name) {
			return s, true
		}
	}
	return skill.Skill{}, false
}

func addUsage(a, b provider.NormalizedUsage) provider.NormalizedUsage {
	return provider.NormalizedUsage{
		UncachedInput: a.UncachedInput + b.UncachedInput,
		CacheRead:     a.CacheRead + b.CacheRead,
		CacheWrite:    a.CacheWrite + b.CacheWrite,
		Output:        a.Output + b.Output,
		Reasoning:     a.Reasoning + b.Reasoning,
	}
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

// parseProposalResponse parses either the preferred raw-Markdown tagged envelope
// (<learn_meta> + <learn_markdown> + <learn_case>) or a legacy single-JSON payload.
func parseProposalResponse(raw string) (*Proposal, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("empty model response")
	}
	if metaRaw, ok := extractXMLBlock(trimmed, "learn_meta", false); ok {
		return parseTaggedProposal(trimmed, metaRaw)
	}
	return parseProposalJSON(trimmed)
}

func parseTaggedProposal(full, metaRaw string) (*Proposal, error) {
	var prop Proposal
	metaJSON := cleanJSONFragment(metaRaw)
	if err := json.Unmarshal([]byte(metaJSON), &prop); err != nil {
		return nil, fmt.Errorf("invalid <learn_meta> JSON (%w): %.200s", err, metaJSON)
	}

	if mdBody, ok := extractXMLBlock(full, "learn_markdown", true); ok {
		prop.MarkdownBody = strings.TrimSpace(mdBody)
	} else if start := strings.Index(full, "<learn_markdown>"); start >= 0 {
		// Tolerate missing </learn_markdown> closing tag if <learn_case> follows or EOF.
		rest := full[start+len("<learn_markdown>"):]
		if caseStart := strings.Index(rest, "<learn_case>"); caseStart >= 0 {
			rest = rest[:caseStart]
		}
		prop.MarkdownBody = strings.TrimSpace(rest)
	}
	if strings.ToLower(strings.TrimSpace(prop.Action)) != "skip" && prop.MarkdownBody == "" {
		return nil, fmt.Errorf("missing <learn_markdown> block for action %q", prop.Action)
	}

	if caseRaw, ok := extractXMLBlock(full, "learn_case", false); ok {
		caseJSON := cleanJSONFragment(caseRaw)
		if caseJSON != "" {
			var lc LearnedCase
			if err := json.Unmarshal([]byte(caseJSON), &lc); err != nil {
				prop.Warnings = append(prop.Warnings, fmt.Sprintf("abstract_case JSON could not be parsed (%v); skill will still be saved without abstract_case", err))
			} else {
				prop.AbstractCase = &lc
			}
		}
	}
	return &prop, nil
}

func extractXMLBlock(s, tag string, useLastClose bool) (string, bool) {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	start := strings.Index(s, openTag)
	if start < 0 {
		return "", false
	}
	rest := s[start+len(openTag):]
	var end int
	if useLastClose {
		end = strings.LastIndex(rest, closeTag)
	} else {
		end = strings.Index(rest, closeTag)
	}
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

func cleanJSONFragment(raw string) string {
	cleaned := strings.TrimSpace(raw)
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
	return cleaned
}

func parseProposalJSON(raw string) (*Proposal, error) {
	cleaned := cleanJSONFragment(raw)
	if cleaned == "" {
		return nil, fmt.Errorf("empty model response")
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
	prop.MarkdownBody = stripFrontmatter(prop.MarkdownBody)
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

	// Check if an existing skill already has the exact same name -> auto-mark as merge
	// and compute line-level diff stats + shrink-guard warning.
	var matchedSkill *skill.Skill
	topicCount := 0
	for i := range existing {
		s := existing[i]
		if s.Name == prop.SkillName {
			cp := s
			matchedSkill = &cp
		}
		if prop.Topic != "" && strings.EqualFold(strings.TrimSpace(s.Topic), prop.Topic) && s.Name != prop.SkillName {
			topicCount++
		}
	}
	if matchedSkill != nil && prop.Action == "create" {
		prop.Action = "merge"
	}
	if matchedSkill != nil && matchedSkill.AbsPath != "" {
		if raw, err := os.ReadFile(matchedSkill.AbsPath); err == nil {
			oldBody := stripFrontmatter(string(raw))
			annotateMergeDiff(prop, oldBody)
		}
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
	md.WriteString(stripFrontmatter(prop.MarkdownBody))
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
	if prop.Action == "merge" && prop.ExistingLines > 0 {
		fmt.Fprintf(&b, "Diff    : +%d / -%d lines (existing %d -> new %d lines)\n",
			prop.LinesAdded, prop.LinesRemoved, prop.ExistingLines, prop.NewLines)
	}
	for _, w := range prop.Warnings {
		fmt.Fprintf(&b, "⚠ Warn  : %s\n", w)
	}
	if prop.Action == "merge" && len(prop.DiffPreview) > 0 {
		b.WriteString("\n--- Diff Preview (vs existing SKILL.md) ---\n")
		b.WriteString(strings.Join(prop.DiffPreview, "\n"))
		totalChanges := prop.LinesAdded + prop.LinesRemoved
		if totalChanges > len(prop.DiffPreview) {
			fmt.Fprintf(&b, "\n... (+%d more changed line(s))", totalChanges-len(prop.DiffPreview))
		}
	} else {
		b.WriteString("\n--- SKILL.md Preview ---\n")
		lines := strings.Split(prop.MarkdownBody, "\n")
		maxLines := 14
		if len(lines) > maxLines {
			b.WriteString(strings.Join(lines[:maxLines], "\n"))
			fmt.Fprintf(&b, "\n... (+%d more line(s))", len(lines)-maxLines)
		} else {
			b.WriteString(prop.MarkdownBody)
		}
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

// stripFrontmatter removes one or more leading YAML frontmatter blocks
// ("---\n...\n---\n") from a SKILL.md so prompt injection, merge diffs, and
// Apply() never emit duplicate frontmatter headers.
func stripFrontmatter(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	for strings.HasPrefix(s, "---\n") {
		rest := s[4:]
		if idx := strings.Index(rest, "\n---\n"); idx >= 0 {
			s = strings.TrimSpace(rest[idx+5:])
			continue
		}
		if strings.HasSuffix(rest, "\n---") {
			return ""
		}
		break
	}
	return s
}

func splitNonEmptyTrimLines(body string) []string {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if body == "" {
		return nil
	}
	return strings.Split(body, "\n")
}

func annotateMergeDiff(prop *Proposal, oldBody string) {
	oldLines := splitNonEmptyTrimLines(oldBody)
	newLines := splitNonEmptyTrimLines(prop.MarkdownBody)
	prop.ExistingLines = len(oldLines)
	prop.NewLines = len(newLines)

	added, removed, preview := computeLineDiff(oldLines, newLines, maxDiffPreviewLines)
	prop.LinesAdded = added
	prop.LinesRemoved = removed
	prop.DiffPreview = preview

	if len(oldLines) >= 15 && (len(newLines) < len(oldLines)*2/3 || removed >= 10) {
		prop.Warnings = append(prop.Warnings, fmt.Sprintf(
			"merge removes %d line(s) (existing %d -> new %d lines); review diff preview to ensure prior knowledge was not dropped",
			removed, len(oldLines), len(newLines),
		))
	}
}

func computeLineDiff(oldLines, newLines []string, maxPreview int) (added, removed int, preview []string) {
	n, m := len(oldLines), len(newLines)
	if n == 0 && m == 0 {
		return 0, 0, nil
	}
	// Fallback to multiset diff for unusually large documents to cap memory/CPU.
	if n*m > 250_000 {
		oldCnt := make(map[string]int, n)
		for _, l := range oldLines {
			oldCnt[l]++
		}
		newCnt := make(map[string]int, m)
		for _, l := range newLines {
			newCnt[l]++
		}
		for _, l := range oldLines {
			if newCnt[l] > 0 {
				newCnt[l]--
				continue
			}
			removed++
			if len(preview) < maxPreview {
				preview = append(preview, "- "+truncateRunes(l, 120))
			}
		}
		for _, l := range newLines {
			if oldCnt[l] > 0 {
				oldCnt[l]--
				continue
			}
			added++
			if len(preview) < maxPreview {
				preview = append(preview, "+ "+truncateRunes(l, 120))
			}
		}
		return added, removed, preview
	}

	// Standard bottom-up LCS DP over lines for exact in-order diff preview.
	dp := make([]int, (n+1)*(m+1))
	stride := m + 1
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i*stride+j] = dp[(i+1)*stride+(j+1)] + 1
			} else if dp[(i+1)*stride+j] >= dp[i*stride+(j+1)] {
				dp[i*stride+j] = dp[(i+1)*stride+j]
			} else {
				dp[i*stride+j] = dp[i*stride+(j+1)]
			}
		}
	}

	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && oldLines[i] == newLines[j]:
			i++
			j++
		case j < m && (i == n || dp[i*stride+(j+1)] > dp[(i+1)*stride+j]):
			added++
			if len(preview) < maxPreview {
				preview = append(preview, "+ "+truncateRunes(newLines[j], 120))
			}
			j++
		default:
			removed++
			if len(preview) < maxPreview {
				preview = append(preview, "- "+truncateRunes(oldLines[i], 120))
			}
			i++
		}
	}
	return added, removed, preview
}
