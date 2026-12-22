package learn

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

var ErrTruncated = errors.New("learn: proposal truncated at output limit")

type Mode string

const (
	Context     Mode = "context"
	Independent Mode = "independent"
)

// Distill never runs the agent loop. The original messages are immutable, even
// for a repair or a targeted merge. Only the final instruction may change.
func Distill(ctx context.Context, p provider.Provider, base provider.TurnRequest, existing []skill.Skill, guidance string, mode Mode) (*Proposal, provider.NormalizedUsage, error) {
	return DistillWithOptions(ctx, p, base, existing, guidance, mode, ReviewOptions{})
}

func DistillWithOptions(ctx context.Context, p provider.Provider, base provider.TurnRequest, existing []skill.Skill, guidance string, mode Mode, opts ReviewOptions) (*Proposal, provider.NormalizedUsage, error) {
	var usage provider.NormalizedUsage
	guidance = strings.TrimSpace(guidance)
	if p == nil {
		return nil, usage, fmt.Errorf("learn: provider must not be nil")
	}
	if mode != Context && mode != Independent {
		return nil, usage, fmt.Errorf("invalid learn mode %q", mode)
	}
	history := base.Messages
	if len(history) == 0 && guidance == "" {
		return nil, usage, fmt.Errorf("nothing to learn yet: run a conversation first, or pass notes via '/learn <topic/notes>'")
	}
	if mode == Independent {
		base.SystemPrompt = learnSystemPrompt
		base.Messages = nil
		base.Tools = nil
	}
	// Changing tool_choice can change the rendered prefix even with the
	// same schemas. Context mode keeps the ordinary declaration. The only
	// operation below is Complete: never dispatch a tool, even on a bad reply.
	base.DisableToolUse = base.DisableToolUse || mode == Independent
	base.WebSearch = false
	base.OnDelta = nil
	base.JSONSchema = nil

	notes := guidance
	if opts.Focus != "" {
		guidance = opts.Focus + "\n" + guidance
	}
	retried := false
	propose := func(text string) (*Proposal, error) {
		repaired := false
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			req := base
			req.Messages = append(base.Messages[:len(base.Messages):len(base.Messages)], provider.NewUserMessage(text))
			resp, err := p.Complete(ctx, req)
			usage = usage.Add(resp.Usage)
			if err != nil {
				return nil, fmt.Errorf("learn model call failed: %w", err)
			}
			if len(resp.ToolCalls) > 0 || resp.StopReason == provider.StopToolUse {
				return nil, fmt.Errorf("learn: unexpected tool call")
			}
			if resp.StopReason == provider.StopMaxTokens {
				if retried || opts.RetryMaxTokens <= 0 {
					return nil, ErrTruncated
				}
				retried = true
				base.MaxTokens = max(base.MaxTokens, opts.RetryMaxTokens)
				if opts.OnRetry != nil {
					opts.OnRetry(base.MaxTokens)
				}
				// Restart from the immutable prefix. Never parse or append an incomplete draft.
				text += "\nPrevious output hit the limit. Return a fresh, concise, complete proposal. Keep only the most useful evidence-backed changes."
				continue
			}
			prop, err := parseProposalResponse(resp.Text)
			if err == nil {
				return prop, nil
			}
			if repaired {
				return nil, fmt.Errorf("parse learn proposal: %w", err)
			}
			repaired = true
			text += "\n\n## Format Repair Reminder\nFor create, return the three tagged blocks <learn_meta>, <learn_markdown> and <learn_case> with raw Markdown. For merge return a single JSON object containing action, skill_name and changes, with no tags. Escape double quotes inside JSON strings."
		}
	}
	var force map[string]bool
	if opts.Target != "" {
		force = map[string]bool{opts.Target: true}
		guidance += "\nOnly merge into " + opts.Target + " or skip."
	}
	prompt, loaded := buildLearnPrompt(history, existing, guidance, force, mode)
	if opts.Target != "" {
		if _, ok := loaded[opts.Target]; !ok {
			return nil, usage, fmt.Errorf("learn: cannot load feedback target %q", opts.Target)
		}
	}
	readCount := 0
	withPages := func(prompt string, loaded map[string]sourceStamp, target string) (*Proposal, error) {
		for {
			prop, err := propose(prompt)
			if err != nil {
				return nil, err
			}
			name := strings.TrimSpace(strings.ToLower(prop.SkillName))
			if target != "" && name != target && !strings.EqualFold(strings.TrimSpace(prop.Action), "skip") {
				if opts.Target != "" {
					return nil, fmt.Errorf("learn: feedback target changed")
				}
				return nil, fmt.Errorf("learn: merge target changed")
			}
			if prop.Action != "read_more" {
				return prop, nil
			}
			if readCount >= maxPageRequests {
				return nil, fmt.Errorf("learn: skill page request limit reached")
			}
			part, err := loaded[name].pages.read(prop.Pages)
			if err != nil {
				return nil, err
			}
			readCount++
			target = name
			prompt += fmt.Sprintf("\nAdditional pages of %q. Merge only into this skill or skip.\n%s", name, part)
		}
	}
	prop, err := withPages(prompt, loaded, opts.Target)
	if err != nil {
		return nil, usage, err
	}
	target := strings.ToLower(strings.TrimSpace(prop.SkillName))
	_, included := loaded[target]
	if !strings.EqualFold(strings.TrimSpace(prop.Action), "skip") && target != "" && !included {
		if _, ok := findSkillByName(existing, target); ok {
			prompt, loaded = buildLearnPrompt(history, existing, guidance, map[string]bool{target: true}, mode)
			if _, ok := loaded[target]; !ok {
				return nil, usage, fmt.Errorf("learn: cannot load merge target %q safely (check file, version history and page limits)", target)
			}
			prop, err = withPages(prompt+fmt.Sprintf("\nMerge into %q preserving still valid knowledge, or skip.", target), loaded, target)
			if err != nil {
				return nil, usage, err
			}
		}
	}
	prop.source = "manual/" + string(mode)
	if opts.Automatic {
		prop.source = "auto/" + string(mode)
	}
	prop.Action = strings.ToLower(strings.TrimSpace(prop.Action))
	prop.SkillName = strings.ToLower(strings.TrimSpace(prop.SkillName))
	if prop.Action == "create" || prop.Action == "merge" {
		if old, ok := findSkillByName(existing, prop.SkillName); ok {
			if err := prop.prepareMerge(old, loaded[prop.SkillName], history, notes, opts); err != nil {
				return nil, usage, err
			}
		} else if prop.Action == "merge" || len(prop.Changes) > 0 {
			return nil, usage, fmt.Errorf("learn: unknown merge target %q", prop.SkillName)
		}
	}
	if err := validateAndAnnotate(prop, existing); err != nil {
		return nil, usage, err
	}
	return prop, usage, nil
}
