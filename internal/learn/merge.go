package learn

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// Change is untrusted model output. Only changes supported by the request's
// own evidence are materialized. Quotes never go into the version journal.
type Change struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Also   string `json:"also,omitempty"`
	Text   string `json:"text"`
	Scope  string `json:"scope"`
	Reason string `json:"reason"`
	Quote  string `json:"quote"`
}

type ChangeNote struct {
	Kind     string `json:"kind"`
	Line     int    `json:"line,omitempty"`
	Scope    string `json:"scope"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence"`
}

type ReviewOptions struct {
	management              *management
	Methods                 MethodHistory
	MaxCases, OrganizeEvery int
	ReviewChanges           bool // Have the model assess support before accepting any new lesson.
	Organize                bool
	Interrupted             bool // checkpoint before compaction or after a provider failure
	StepLimited             bool // allow only locally evidenced intermediate lessons
	observations            []stepObservation

	OnSuggestions  func([]Suggestion)
	OnEffects      func([]Effect, []MethodPath)
	OnLocal        func([]LocalDecision)
	EvidenceStart  int // earliest original message eligible as new evidence
	RetryMaxTokens int // zero disables the single truncation retry
	OnRetry        func(int)
	Target         string // restrict a feedback review to the observed skill
	Focus          string // runtime observations, never accepted as evidence
	Automatic      bool
	routing        bool // task review is complete, choose destinations
	legacyAppend   bool
	Recheck        *Proposal // a saved blocked patch, never model-supplied
	OnPartial      func(*Proposal, provider.NormalizedUsage) error
	// Synthetic user-role messages (hooks, summaries, continuations) cannot
	// substantiate a correction. Indices refer to the original snapshot.
	Synthetic map[int]bool
}

func (opts ReviewOptions) evidence(history []provider.Message, guidance, quote string) string {
	quote = strings.TrimSpace(quote)
	if utf8.RuneCountInString(quote) < 6 || secretRe.MatchString(quote) {
		return ""
	}
	tag := fmt.Sprintf("%x", sha256.Sum256([]byte(quote)))[:12]
	if !opts.Automatic && strings.Contains(guidance, quote) {
		return "manual notes #" + tag
	}
	for i := len(history) - 1; i >= max(0, opts.EvidenceStart); i-- {
		msg := history[i]
		if opts.Synthetic[i] {
			continue
		}
		if msg.Role == provider.RoleUser && strings.Contains(msg.Content, quote) {
			return fmt.Sprintf("user[%d] #%s", i, tag)
		}
	}
	if opts.observations == nil {
		opts.observations = stepObservations(history, opts.EvidenceStart)
	}
	return opts.stepEvidence(Change{Quote: quote})
}

type sourceStamp struct {
	visible        string // unannotated body excerpt shown during routing
	cases          []Case
	versions       int
	skill, history [sha256.Size]byte
	pages          *skillPages
}

func (s sourceStamp) fullBody() string {
	body := s.visible
	if s.pages != nil {
		body = strings.Join(s.pages.parts, "\n")
	}
	if ContainsSecret(body) {
		return ""
	}
	return body
}

func historyFingerprint(skillPath string) ([sha256.Size]byte, error) {
	raw, err := readLocal(filepath.Join(filepath.Dir(skillPath), historyFile))
	return sha256.Sum256([]byte(raw)), err
}

// Bind the patch to the exact bytes supplied to the model. Never rebase a
// delayed proposal on a file edited during the provider request.
func (p *Proposal) prepareMerge(target skill.Skill, digest sourceStamp, history []provider.Message, guidance string, opts ReviewOptions, repair repairFunc) error {
	raw, err := os.ReadFile(target.AbsPath)
	if err != nil || sha256.Sum256(raw) != digest.skill {
		return fmt.Errorf("skill changed during learning; retry /learn")
	}
	p.sourcePath, p.sourceHash, p.sourceHistory, p.prepared = target.AbsPath, digest.skill, digest.history, true
	p.Action = "merge"
	if target.Description != "" {
		p.Description = target.Description
	}
	if target.Topic != "" {
		p.Topic = target.Topic
	}
	old := stripFrontmatter(string(raw))
	normalized := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
	if strings.HasPrefix(normalized, "---\n") {
		if end := strings.Index(normalized[4:], "\n---\n"); end >= 0 {
			header := strings.Split(normalized[:end+8], "\n")
			for i, line := range header {
				if strings.HasPrefix(line, "updated_at:") {
					header[i] = "updated_at: " + time.Now().UTC().Format(time.RFC3339Nano)
				}
			}
			p.header = strings.Join(header, "\n")
		}
	}
	if len(p.Changes) > 0 || opts.ReviewChanges && p.Example != nil {
		if err := p.reviewBatch(old, digest, history, guidance, opts, repair); err != nil {
			return err
		}
	} else if p.MarkdownBody == "" {
		p.MarkdownBody = old
	} else {
		// Older clients return a complete document. Only a literal extension
		// can be accepted without approving arbitrary rewrites or omissions.
		p.MarkdownBody = stripFrontmatter(p.MarkdownBody)
		if p.MarkdownBody != old && !opts.legacyAppend {
			p.Blocked = "updates require targeted changes with evidence; retry /learn with the scope and a verified observation"
		} else if p.MarkdownBody != old && !strings.HasPrefix(p.MarkdownBody, old+"\n") {
			p.Blocked = "whole-document rewrite would change existing rules; provide targeted changes with evidence"
		}
	}
	if p.Blocked != "" {
		p.AbstractCase = nil
	}
	if p.Blocked == "" && old == p.MarkdownBody && p.memory.Cases == nil && !opts.Organize {
		p.Action = "skip"
		p.SkipReason = "already documented"
		if opts.ReviewChanges && (len(p.Checks) > 0 || len(p.Warnings) > 0) {
			p.SkipReason = "no new supported changes after evidence review"
		}
		return nil
	}
	if utf8.RuneCountInString(p.MarkdownBody) > maxExistingBody {
		return fmt.Errorf("merged skill exceeds learning limit; split it before saving")
	}
	annotateMergeDiff(p, old)
	return nil
}

func applyChanges(old string, edits []Change, history []provider.Message, guidance string, opts ReviewOptions) (string, []ChangeNote, error) {
	return materialize(old, edits, func(_ int, c Change) (string, error) {
		if opts.StepLimited {
			if proof := opts.stepEvidence(c); proof != "" && !strings.Contains(old, strings.TrimSpace(c.Quote)) {
				return proof, nil
			}
			return "", errors.New("no new evidence for partial lesson")
		}
		if strings.Contains(old, strings.TrimSpace(c.Quote)) || strings.TrimSpace(c.Quote) == "" {
			return "", &repairableError{"does not cite new evidence"}
		}
		evidence := opts.evidence(history, guidance, c.Quote)
		if evidence == "" {
			return "", &repairableError{"has no matching user or tool evidence"}
		}
		return evidence, nil
	})
}

// Reuse the same structural checks when composing locally verified patches.
// The model-facing path above always validates evidence against the transcript.
func materialize(old string, edits []Change, evidence func(int, Change) (string, error)) (string, []ChangeNote, error) {
	lines := strings.Split(old, "\n")
	positions := make(map[string]int)
	seen := make(map[string]bool)
	for i, line := range lines {
		if _, ok := positions[line]; ok {
			positions[line] = -1
		} else {
			positions[line] = i
		}
		seen[strings.TrimSpace(line)] = true
	}
	used := make(map[int]bool)
	merged := make(map[int]bool)
	var notes []ChangeNote
	var additions []string
	for i, c := range edits {
		fail := func(reason string) (string, []ChangeNote, error) {
			return "", nil, errors.New(reason)
		}
		if c.Kind == "conflict" {
			return fail("is unresolved")
		}
		text := strings.TrimSpace(c.Text)
		if text == "" || text == "---" || strings.TrimSpace(c.Scope) == "" || strings.TrimSpace(c.Reason) == "" || strings.ContainsAny(c.Text+c.Scope+c.Reason, "\n\r\x00") || secretRe.MatchString(c.Scope+c.Reason+c.Text) {
			return "", nil, &repairableError{"needs a safe single-line rule, scope and reason"}
		}
		n := ChangeNote{Kind: c.Kind, Scope: c.Scope, Reason: c.Reason}
		if c.Kind != "consolidate" && c.Also != "" {
			return fail("unexpected second target")
		}
		switch c.Kind {
		case "correct", "exception", "consolidate":
			idx, ok := positions[c.Target]
			if !ok || idx < 0 || strings.TrimSpace(c.Target) == "" {
				return fail("does not identify one unique original line")
			}
			if used[idx] {
				return fail("competes for the same original line")
			}
			if c.Kind == "consolidate" {
				other, ok := positions[c.Also]
				next := idx + 1
				for next < len(lines) && strings.TrimSpace(lines[next]) == "" {
					next++
				}
				if !ok || other != next || used[other] || !strings.HasPrefix(c.Target, "- ") || !strings.HasPrefix(c.Also, "- ") || !strings.HasPrefix(c.Text, "- ") || utf8.RuneCountInString(c.Text) >= utf8.RuneCountInString(c.Target+c.Also) || seen[text] {
					return fail("needs two adjacent unique bullets and a shorter combined rule")
				}
				used[other] = true
				for j := idx + 1; j <= other; j++ {
					merged[j] = true
				}
			}
			used[idx] = true
			n.Line = idx + 1
			if text == strings.TrimSpace(c.Target) && c.Kind == "correct" {
				continue
			}
		case "add":
			if c.Target != "" {
				return fail("cannot replace an existing line with add")
			}
		default:
			return fail("has an unknown operation")
		}
		var err error
		n.Evidence, err = evidence(i, c)
		if err != nil {
			return "", nil, err
		}
		if c.Kind == "exception" {
			text = fmt.Sprintf("- Exception (%s) — %s", c.Scope, text)
		}
		if seen[text] {
			if c.Kind == "correct" {
				return fail("duplicates another rule")
			}
			continue
		}
		seen[text] = true
		if c.Kind == "correct" || c.Kind == "consolidate" {
			lines[n.Line-1] = c.Text
		} else if c.Kind == "exception" {
			lines[n.Line-1] += "\n" + text
		} else {
			additions = append(additions, text)
		}
		notes = append(notes, n)
	}
	if len(merged) > 0 {
		kept := lines[:0]
		for i, line := range lines {
			if !merged[i] {
				kept = append(kept, line)
			}
		}
		lines = kept
	}
	body := strings.Join(lines, "\n")
	if len(additions) > 0 {
		if body == "" {
			body = strings.Join(additions, "\n\n")
		} else {
			body += "\n\n" + strings.Join(additions, "\n")
		}
	}
	return body, notes, nil
}
