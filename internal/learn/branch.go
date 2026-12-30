package learn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	proposals, usage, err := distill(ctx, p, base, existing, guidance, mode, opts)
	if err != nil {
		return nil, usage, err
	}
	return proposals[0], usage, nil
}

// DistillBatch reviews the task before choosing destinations. Explicit maintenance
// operations remain confined to their requested Skill.
func DistillBatch(ctx context.Context, p provider.Provider, base provider.TurnRequest, existing []skill.Skill, guidance string, mode Mode, opts ReviewOptions) ([]*Proposal, provider.NormalizedUsage, error) {
	opts.routing = opts.Target == "" && !opts.Organize && opts.Recheck == nil
	return distill(ctx, p, base, existing, guidance, mode, opts)
}

func distill(ctx context.Context, p provider.Provider, base provider.TurnRequest, existing []skill.Skill, guidance string, mode Mode, opts ReviewOptions) ([]*Proposal, provider.NormalizedUsage, error) {
	var usage provider.NormalizedUsage
	guidance = strings.TrimSpace(guidance)
	if p == nil {
		return nil, usage, fmt.Errorf("learn: provider must not be nil")
	}
	if mode != Context && mode != Independent {
		return nil, usage, fmt.Errorf("invalid learn mode %q", mode)
	}
	history := base.Messages
	if len(history) == 0 && guidance == "" && !opts.Organize {
		return nil, usage, fmt.Errorf("nothing to learn yet: run a conversation first, or pass notes via '/learn <topic/notes>'")
	}
	if opts.Organize && opts.Target == "" {
		return nil, usage, fmt.Errorf("whole review requires a target skill")
	}
	opts.StepLimited = opts.StepLimited || opts.Interrupted
	// Old checkpoints may lack EvidenceStart. Standalone callers may
	// supply just a tool batch, with no real user message to anchor it.
	if opts.StepLimited || opts.Automatic {
		if start := opts.turnStart(history); opts.StepLimited || start < len(history) {
			opts.EvidenceStart = start
		}
	}
	opts.observations = stepObservations(history, opts.EvidenceStart)
	if opts.StepLimited && len(opts.observations) == 0 {
		return []*Proposal{{Action: "skip", SkipReason: "no observations from incomplete turn"}}, usage, nil
	}
	if mode == Independent {
		base.SystemPrompt = learnSystemPrompt
		if opts.StepLimited {
			base.SystemPrompt = stepPrompt
		}
		if opts.routing || opts.management != nil {
			base.SystemPrompt = ""
		}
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
	boundary := opts.provenance(history)
	guidance += boundary
	if opts.Focus != "" {
		guidance = opts.Focus + "\n" + guidance
	}
	var candidates []assessment
	var tests []methodTest
	var answer, index, outcomePrompt string
	if opts.management == nil && !opts.Organize && !opts.StepLimited && opts.OnEffects != nil && mode == Context && opts.Recheck == nil {
		candidates, answer = traceCandidates(history, opts.Synthetic, existing, base.Tools...)
		index = effectPrompt(candidates)
		if index != "" && opts.routing && opts.ReviewChanges {
			index += "When observations refute the method itself, propose a correction now or mark its effect with \"revisit\":true for reconsideration.\n"
		}
		tests, outcomePrompt = opts.outcomeTests(history, candidates, existing, base.Tools)
		if !opts.routing {
			index += outcomePrompt
		}
	}
	var local json.RawMessage
	// Local chains use only the latest real turn, even when manual learning
	// can draw on the full history for other kinds of evidence.
	trace := opts
	var ledger string
	if opts.OnLocal != nil && mode == Context && opts.Recheck == nil && !opts.Organize {
		if start := opts.turnStart(history); start != trace.EvidenceStart {
			trace.EvidenceStart = start
			trace.observations = stepObservations(history, start)
		}
		ledger = trace.localIndex()
		if !opts.routing {
			index += ledger
		}
	}
	// One truncation retry per review. Only this stage may use the larger limit.
	retried := false
	ask := func(text string, decode func(string) error) error {
		repaired := false
		limit := base.MaxTokens
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			req := base
			req.MaxTokens = limit
			req.Messages = append(base.Messages[:len(base.Messages):len(base.Messages)], provider.NewUserMessage(text))
			resp, err := p.Complete(ctx, req)
			usage = usage.Add(resp.Usage)
			if err != nil {
				return failedAt("provider request", fmt.Errorf("learn model call failed: %w", err))
			}
			if len(resp.ToolCalls) > 0 || resp.StopReason == provider.StopToolUse {
				return failedAt("unexpected tool call", fmt.Errorf("learn: unexpected tool call"))
			}
			if resp.StopReason == provider.StopMaxTokens {
				if retried || opts.RetryMaxTokens <= 0 {
					return ErrTruncated
				}
				retried = true
				limit = max(limit, opts.RetryMaxTokens)
				if opts.OnRetry != nil {
					opts.OnRetry(limit)
				}
				// Restart from the immutable prefix. Never parse or append an incomplete draft.
				text += "\nPrevious output hit the limit. Return a fresh, concise, complete proposal. Keep only the most useful evidence-backed changes."
				continue
			}
			err = decode(resp.Text)
			if err == nil {
				return nil
			}
			if repaired {
				return failedAt("invalid response", fmt.Errorf("parse learn proposal: %w", err))
			}
			repaired = true
			if strings.HasPrefix(text, organizePrompt) {
				text += "\nReturn <learn_meta> with valid JSON and <learn_markdown> with the complete raw manual or skip."
				continue
			}
			if opts.StepLimited || opts.routing || opts.management != nil {
				text += "\nReturn only the requested complete JSON object in the exact schema."
				continue
			}
			text += "\nFormat Repair Reminder: Return a single JSON object with action and evidence-backed changes or skip."
		}
	}
	if opts.management != nil {
		prop, err := opts.management.plan(ask, existing, notes)
		if err != nil {
			return nil, usage, err
		}
		return []*Proposal{prop}, usage, nil
	}
	propose := func(text string) (*Proposal, error) {
		var prop *Proposal
		err := ask(text, func(raw string) error {
			var e error
			prop, e = parseProposalResponse(raw)
			return e
		})
		return prop, err
	}
	var input, comparisons string
	if opts.routing {
		input = taskInput(history, notes, mode, opts) + boundary
		review, quotes, err := reviewTask(ask, input, ledger, &local)
		if err != nil {
			return nil, usage, failedAt("task review", fmt.Errorf("learn task review: %w", err))
		}
		if opts.ReviewChanges && len(quotes) > 0 {
			comparisons = opts.comparisonContext(history, quotes)
		}
		guidance = "Reviewed task (reference only):\n" + review + "\n" + guidance
	}
	var force map[string]bool
	if opts.Target != "" {
		force = map[string]bool{opts.Target: true}
		guidance += "\nOnly merge into " + opts.Target + " or skip."
	}
	prompt, loaded := buildLearnPrompt(history, existing, guidance, force, mode, opts)
	if opts.Target != "" {
		if _, ok := loaded[opts.Target]; !ok {
			return nil, usage, fmt.Errorf("learn: cannot load feedback target %q", opts.Target)
		}
	}
	var additionalPages strings.Builder
	withPages := func(prompt string, loaded map[string]sourceStamp, target string, prop *Proposal) (*Proposal, error) {
		readCount := 0
		for {
			if prop == nil {
				var err error
				prop, err = propose(prompt + index)
				if err != nil {
					return nil, err
				}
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
			// A later replan cannot request the same page again.
			stamp := loaded[name]
			stamp.visible += "\n" + part
			loaded[name] = stamp
			fmt.Fprintf(&additionalPages, "\nAlready read for %q (reference only):\n%s", name, part)
			readCount++
			target = name
			prop = nil
			prompt += fmt.Sprintf("\nAdditional pages of %q. Return one proposal for this skill only (merge, read_more or skip).\n%s", name, opts.Methods.annotate(name, part))
		}
	}
	var advice string
	if opts.OnSuggestions != nil && opts.Target == "" && !opts.Organize && opts.Recheck == nil && slices.ContainsFunc(existing, func(g skill.Skill) bool { return g.Scope == "workspace" }) {
		advice = suggestionPrompt
		if !opts.routing {
			prompt += advice
		}
	}
	var effects []Effect
	var outcomes json.RawMessage
	report := func() {
		if ctx.Err() != nil {
			return
		}
		if ledger != "" && len(local) > 0 {
			opts.OnLocal(trace.localDecisions(history, existing, base.Tools, local))
		}
		if opts.StepLimited || opts.OnEffects == nil {
			return
		}
		observed := opts.outcomes(history, tests, outcomes)
		if len(effects) > 0 || len(observed) > 0 {
			opts.OnEffects(effects, append(methodPaths(candidates, true), observed...))
		}
	}
	var verified []*Proposal
	var replan []string
	supplement := false
	// Each destination gets its own source, repair and validation. Unrelated
	// drafts never share a target or an evidence decision.
	finish := func(prop *Proposal) (*Proposal, error) {
		sources := loaded
		var err error
		var priorPages string
		if opts.Organize {
			prop = &Proposal{Action: "merge", SkillName: opts.Target}
		} else if prior := opts.Recheck; prior != nil {
			stamp, ok := sources[prior.SkillName]
			if !prior.CanRetry() || prior.SkillName != opts.Target || !ok || prior.sourceHash != stamp.skill || prior.sourceHistory != stamp.history {
				return nil, fmt.Errorf("learn: cannot recheck a changed or missing target")
			}
			priorPages, err = stamp.pages.restoreTargets(prior.Changes)
			if err != nil {
				return nil, err
			}
			prop = &Proposal{Action: "merge", SkillName: prior.SkillName, Changes: prior.Changes}
		} else {
			prop, err = withPages(prompt, sources, opts.Target, prop)
			if err != nil {
				return nil, err
			}
		}
		target := strings.ToLower(strings.TrimSpace(prop.SkillName))
		_, included := sources[target]
		if !strings.EqualFold(strings.TrimSpace(prop.Action), "skip") && target != "" && !included {
			if _, ok := findSkillByName(existing, target); ok {
				var prompt string
				prompt, sources = buildLearnPrompt(history, existing, guidance, map[string]bool{target: true}, mode, opts)
				if _, ok := sources[target]; !ok {
					return nil, fmt.Errorf("learn: cannot load merge target %q safely (check file, version history and page limits)", target)
				}
				prop, err = withPages(prompt+fmt.Sprintf("\nReturn one proposal only. Merge into %q preserving still valid knowledge, or skip.", target), sources, target, nil)
				if err != nil {
					return nil, err
				}
			}
		}
		if !opts.routing && index != "" {
			local = prop.Local
			if !opts.StepLimited {
				effects = validateEffects(candidates, answer, prop.Effects)
				outcomes = prop.Outcomes
			}
		}
		if !opts.routing && advice != "" && len(prop.Suggestions) > 0 {
			opts.OnSuggestions(checkSuggestions(prop.Suggestions, sources, existing))
		}
		prop.Suggestions = nil
		prop.Effects, prop.Outcomes, prop.Local = nil, nil, nil
		prop.source = "manual/" + string(mode)
		if opts.Automatic {
			prop.source = "auto/" + string(mode)
		}
		prop.Action = strings.ToLower(strings.TrimSpace(prop.Action))
		prop.SkillName = strings.ToLower(strings.TrimSpace(prop.SkillName))
		prop.Layout = nil
		if opts.StepLimited {
			prop = partialLessons(prop, history, opts, existing)
		}
		if prop.Action == "create" || prop.Action == "merge" {
			stamp := sources[prop.SkillName]
			if !opts.ReviewChanges {
				prop.selectCase(stamp.cases, history, opts)
			}
			repair := func(items []repairItem, partial *Proposal) (map[int]editRepair, error) {
				if len(partial.Changes) > 0 && opts.OnPartial != nil {
					if err := validateAndAnnotate(partial, existing); err != nil {
						return nil, err
					}
					if err := opts.OnPartial(partial, usage); err != nil {
						return nil, err
					}
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				// A single batch call, no tools, continuations or recursive repairs.
				text, compact := opts.repairInstruction(items)
				canReplan := opts.routing && !supplement && opts.ReviewChanges
				if opts.ReviewChanges {
					if compact {
						text += comparisons
					} else {
						text += boundary
					}
					// The planner can edit only pages it saw. The independent
					// reviewer needs the entire frozen destination before adding.
					if slices.ContainsFunc(items, func(i repairItem) bool { return i.Example != nil || i.Draft.Kind == "add" }) {
						stamp.visible = stamp.fullBody()
						if prop.Action == "merge" && stamp.visible == "" && stamp.pages != nil {
							return nil, errors.New("cannot review full guide with sensitive content")
						}
					}
					text += qualityContext(prop, stamp, existing, sources, canReplan)
					if len(verified) > 0 {
						text += verifiedOutline(verified, true)
					}
				}
				if priorPages != "" {
					text = "Existing rules (reference only, never evidence):\n" + priorPages + "\n" + text
				}
				if mode == Independent && !compact {
					text = formatHistoryForLearn(history, opts.Synthetic) + "\n" + text
				}
				if notes != "" && !opts.Automatic {
					text = "Original user notes:\n" + notes + "\n" + text
				}
				req := base
				if mode == Independent || compact {
					// When every draft has a source, isolate the reviewer from the first
					// answer and its rationale. Keep the configured generation settings.
					req.SystemPrompt, req.Tools, req.Messages, req.DisableToolUse = "", nil, nil, true
				}
				req.Messages = append(req.Messages[:len(req.Messages):len(req.Messages)], provider.NewUserMessage(text))
				resp, err := p.Complete(ctx, req)
				usage = usage.Add(resp.Usage)
				var warning string
				switch {
				case err != nil:
					warning = "provider request failed"
				case resp.StopReason == provider.StopMaxTokens:
					err = ErrTruncated
					warning = "output limit reached"
				case len(resp.ToolCalls) > 0 || resp.StopReason == provider.StopToolUse:
					warning = "unexpected tool call"
				default:
					if fixes := decodeRepairs(resp.Text); fixes != nil {
						if canReplan {
							for _, item := range items {
								r := fixes[item.ID]
								if reason := singleLine(r.Reason); r.Decision == "replan" && reason != "" && !ContainsSecret(reason) {
									replan = append(replan, reason)
								}
							}
						}
						return fixes, nil
					}
					warning = "invalid repair response"
				}
				if len(partial.Changes) > 0 {
					prop.Warnings = append(prop.Warnings, "Evidence review incomplete: "+warning+". Kept previously verified edits.")
					return nil, nil
				}
				if err == nil {
					err = errors.New(warning)
				}
				return nil, failedAt("evidence review / "+warning, fmt.Errorf("learn: evidence review: %w", err))
			}
			if old, ok := findSkillByName(existing, prop.SkillName); ok {
				if err := prop.prepareMerge(old, sources[prop.SkillName], history, notes, opts, repair); err != nil {
					return nil, err
				}
				due := opts.OrganizeEvery > 0 && stamp.versions > 0 && stamp.versions%opts.OrganizeEvery == 0
				if prop.Action == "merge" && prop.Blocked == "" && !opts.StepLimited && opts.Recheck == nil && (opts.Organize || due) {
					if mode == Independent {
						base.SystemPrompt = ""
					}
					audit := independentAudit(ctx, p, base, &usage)
					if err := prop.organize(propose, audit, history, opts, stamp.cases); err != nil {
						if opts.Organize || ctx.Err() != nil {
							return nil, err
						}
						prop.Warnings = append(prop.Warnings, "Whole-skill review deferred. Original verified edits retained.")
					}
				}
			} else if opts.StepLimited && !opts.ReviewChanges && prop.Action == "create" {
				body, notes, err := applyChanges("", prop.Changes, history, "", opts)
				if err != nil {
					return nil, err
				}
				prop.MarkdownBody, prop.notes, prop.Changes = strings.TrimSpace(body), notes, nil
				for _, note := range notes {
					prop.Checks = append(prop.Checks, Check{"verified", note.Evidence})
				}
			} else if prop.Action == "create" && (!opts.legacyAppend || len(prop.Changes) > 0) {
				// Construct the body exclusively from supported additions. Reuse the
				// same per-item repair as merge, including partial checkpoints.
				prop.MarkdownBody, prop.AbstractCase = "", nil
				if err := prop.reviewBatch("", sourceStamp{}, history, notes, opts, repair); err != nil {
					return nil, err
				}
				if supplement && len(prop.Changes) == 0 && prop.Blocked == "" && prop.memory.Edit != nil {
					// A Case-only supplement belongs to the already verified
					// create. It must never authorize an empty standalone Skill.
					for _, first := range verified {
						if first.Action == "create" && first.SkillName == prop.SkillName {
							first.joinMemory(prop)
							break
						}
					}
				}
				if len(prop.Changes) == 0 || prop.Blocked != "" {
					prop = &Proposal{Action: "skip", SkipReason: "no supported methods for new skill", Checks: prop.Checks}
				} else {
					prop.Changes = nil
				}
			} else if prop.Action == "merge" || len(prop.Changes) > 0 {
				return nil, fmt.Errorf("learn: unknown merge target %q", prop.SkillName)
			}
		}
		prop.Example = nil
		if err := validateAndAnnotate(prop, existing); err != nil {
			return nil, err
		}
		if !opts.legacyAppend {
			prop.AbstractCase = nil
		}
		if opts.routing && prop.Blocked == "" && prop.Action != "skip" {
			verified = append(verified, prop)
		}
		return prop, nil
	}
	if !opts.routing {
		prop, err := finish(nil)
		if err != nil {
			return nil, usage, err
		}
		report()
		return []*Proposal{prop}, usage, nil
	}
	var batch proposalBatch
	format := batchFormat(advice != "")
	instruction := prompt + index + advice + format
	if len(existing) > len(loaded) || advice != "" {
		instruction += compareBeforeRouting
	}
	if err := ask(instruction, batch.lookupOrDecode); err != nil {
		return nil, usage, failedAt("proposal generation", err)
	}
	if len(batch.Inspect) > 0 {
		names := map[string]bool{}
		for _, name := range batch.Inspect {
			names[name] = true
		}
		prompt, loaded = buildLearnPrompt(history, existing, guidance, names, mode, opts)
		batch = proposalBatch{}
		if err := ask(prompt+index+advice+format, batch.decode); err != nil {
			return nil, usage, failedAt("catalog comparison", err)
		}
	}
	if len(local) == 0 {
		local = batch.Local
	}
	if index != "" {
		effects = validateEffects(candidates, answer, batch.Effects)
		index = ""
	}
	if advice != "" && len(batch.Suggestions) > 0 {
		opts.OnSuggestions(checkSuggestions(batch.Suggestions, loaded, existing))
	}
	proposals, batchErr := checkBatch(ctx, batch, nil, finish)
	if batchErr == nil {
		covered := verifiedOutline(proposals, false)
		if opts.ReviewChanges {
			replan = append(replan, revisionRequests(effects, verified, existing)...)
		}
		// Judge later evidence in the existing independent audit, without
		// showing the proposal author's attribution or reasoning.
		extra, err := missingLessons(ask, input, covered, outcomePrompt, replan, &outcomes)
		if err != nil {
			batchErr = failedAt("coverage review", fmt.Errorf("learn coverage review: %w", err))
		} else if extra != "" {
			// Keep the same instructions on follow-up page requests.
			prompt += additionalPages.String() + extra
			guidance += extra
			supplement = true
			var more proposalBatch
			if err = ask(prompt+batchFormat(false), more.decode); err == nil {
				var additions []*Proposal
				additions, err = checkBatch(ctx, more, proposals, finish)
				proposals = append(proposals, additions...)
			}
			if err != nil {
				batchErr = failedAt("supplement", fmt.Errorf("learn supplement: %w", err))
			}
		}
	}
	if len(proposals) == 0 && batchErr == nil {
		reason := batch.SkipReason
		if reason == "" {
			reason = "no new supported lessons"
		}
		proposals = []*Proposal{{Action: "skip", SkipReason: reason}}
	}
	report()
	return proposals, usage, batchErr
}
