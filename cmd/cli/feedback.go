package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Stamp the bytes actually returned by read_skill, before the output guard
// clips them. Reading the file again at the end of a long turn can misattribute
// an action to a different revision.
func versionedSkillTool(def tool.ToolDef, feedback *learn.Feedback) tool.ToolDef {
	read := def.Handler
	def.Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
		text, err := read(ctx, args)
		if err != nil {
			return text, err
		}
		header, body, ok := strings.Cut(text, "\n\n")
		if !ok {
			return text, nil
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(text, "# Skill: "), "\n")
		hint := "# When applying a step, cite it if the tool offers skill_use: " + name + "|<exact quote of 6+ characters from that step>\n"
		// Topic reads already carry the revision of the entire file.
		head, revision, indexed := strings.Cut(header, "\n# Revision: ")
		if !indexed {
			revision = skill.Revision([]byte(body))
		}
		if feedback != nil {
			body = feedback.Guide(name, body)
		}
		return "# Revision: " + revision + "\n" + hint + head + "\n\n" + body, nil
	}
	return def
}

var repeatedGuidance = regexp.MustCompile(`(?i)我(已[经]?|之前|刚才|上次|都)?说过|我[都已]*说了[好几很多少0-9一二三四五六七八九十]*[次遍]|上次[就已]*说|又要我提醒|再说一遍|as (i|we) (already )?(said|told)|i already (said|told|asked)`)
var correctionCue = regexp.MustCompile(`(?i)这(个|条)?(经验|方法|步骤|规则|思路).{0,10}(不对|错了|失效|过期|误导|不适用)|(?:skill|playbook|procedure|rule) (?:is |was )?(?:outdated|stale|wrong|misleading)`)

// Only link a follow-up to an explicitly named skill or an unambiguous
// previous read. A complaint is a review signal, never a negative vote.
func priorUse(prompt string, previous map[string]skill.Use) (skill.Use, bool) {
	var only, named skill.Use
	count, hits := 0, 0
	for _, u := range previous {
		if !u.Read {
			continue
		}
		only = u
		count++
		if strings.Contains(strings.ToLower(prompt), u.Name) {
			named = u
			hits++
		}
	}
	if hits == 1 {
		return named, true
	}
	return only, count == 1
}

// The plain CLI observes synchronously. The TUI passes the same frozen snapshot to observation and learning.
func (l *learningController) observe(turn *agent.TurnResult) string {
	if l == nil || l.feedback == nil {
		return ""
	}
	if turn == nil {
		l.turnFeedback = turnFeedback{}
		return ""
	}
	return l.turnFeedback.observeSnapshot(l, turn, l.sess.LearningSnapshot())
}

func (f *turnFeedback) observeSnapshot(l *learningController, turn *agent.TurnResult, snap agent.LearningSnapshot) string {
	prior := f.recent
	*f = turnFeedback{recent: map[string]skill.Use{}}
	if snap.LastTurn >= len(snap.Request.Messages) {
		return ""
	}
	prompt := snap.Request.Messages[snap.LastTurn].Content
	uses := append([]skill.Use(nil), turn.Skills...)
	repeat := repeatedGuidance.MatchString(prompt)
	if repeat || correctionCue.MatchString(prompt) {
		if u, ok := priorUse(prompt, prior); ok {
			f.focus = fmt.Sprintf("Consider whether the user corrected %s or introduced a new requirement. Preserve unrelated steps. Correct only if new evidence disproves an existing step, otherwise skip.", u.Name)
			f.feedbackReason = "possible user correction"
			if repeat {
				f.feedbackReason = "possible repeated guidance"
				uses = append(uses, skill.Use{Name: u.Name, Version: u.Version, Reminder: true})
			}
		}
	}
	var lines []string
	for _, u := range turn.Skills {
		if u.Version == "" {
			continue
		}
		f.recent[u.Name] = u
		if !u.Read {
			continue
		}
		state := "read"
		if !u.Complete {
			state = "partial"
		}
		if u.CitedActions > 0 {
			state += fmt.Sprintf(" · cited actions %d", u.CitedActions)
		}
		if u.UnmatchedCitations > 0 {
			state += fmt.Sprintf(" · unmatched citations %d", u.UnmatchedCitations)
		}
		if u.Check != "" {
			state += " · command " + u.Check
		}
		// Task-first review attributes prior Skill use in the effects section.
		// Reading a Skill alone should not nominate it as the destination.
		if (f.focus == "" && (l.cfg.TaskReview == nil || !*l.cfg.TaskReview)) || u.Check == "failed" && f.feedbackReason == "" {
			f.focus = fmt.Sprintf("Review the use of %s (%s). A citation or a zero exit status alone does not establish usefulness.", u.Name, state)
			if u.Check == "failed" {
				f.feedbackReason = "cited command failed"
			}
		}
		lines = append(lines, u.Name+" · "+state)
	}
	cost := learn.TurnCost{Steps: turn.Steps, Tokens: turn.Usage.TotalTokens(), CacheRead: turn.Usage.CacheRead}
	recent := snap.Request.Messages[snap.LastTurn:]
	if len(turn.FoldedTrace) > 0 {
		recent = turn.FoldedTrace
	}
	for _, m := range recent {
		cost.Calls += len(m.ToolCalls)
		for _, result := range m.ToolResults {
			if result.IsError {
				var info struct {
					Error string `json:"error"`
				}
				if json.Unmarshal([]byte(result.Content), &info) == nil && info.Error == "timeout" {
					cost.Timeouts++
				}
			}
		}
	}
	var paths []learn.MethodPath
	if len(lines) > 0 && !turn.StoppedByGuard && !turn.Truncated {
		paths = learn.TracePaths(recent, snap.Request.Tools...)
		if len(paths) > 0 && f.feedbackReason == "" && l.mode() == learn.Context {
			if name := l.feedback.Methods().Recheck(paths); name != "" {
				f.feedbackReason = "method recheck"
				f.focus = "Prior counterexample in " + name + ". Assess relevance to this task independently."
			}
		}
	}
	var clue skill.Use
	if u, ok := priorUse(prompt, prior); ok {
		for i := snap.LastTurn - 1; i >= 0; i-- {
			m := snap.Request.Messages[i]
			if snap.Synthetic[i] {
				continue
			}
			if m.Role == provider.RoleAssistant && learn.NewClue(m.Content, recent) {
				clue = u
			}
			break
		}
	}
	if err := l.feedback.Observe(uses, cost, paths, clue); err != nil {
		return "Skill feedback not saved: " + err.Error()
	}
	if len(lines) == 0 {
		return ""
	}
	if len(paths) > 0 {
		linked := 0
		for _, p := range paths {
			if p.InAnswer {
				linked++
			}
		}
		lines = append(lines, fmt.Sprintf("method matches %d · result overlaps %d", len(paths), linked))
	}
	return "Skills · " + strings.Join(lines, " / ") + " · /learn --stats"
}

func (l *learningController) rate(ctx context.Context, fields []string) (func() learnResult, string, error) {
	if len(fields) < 3 {
		return nil, "", fmt.Errorf("usage: /learn --feedback NAME helpful|stale|misleading|irrelevant [evidence]")
	}
	name, verdict := fields[1], fields[2]
	use, ok := l.recent[name]
	if !ok {
		return nil, "", fmt.Errorf("no unrated observation of %q in the last turn", name)
	}
	snap := l.sess.LearningSnapshot()
	if snap.LastTurn >= len(snap.Request.Messages) {
		return nil, "", fmt.Errorf("no current user turn")
	}
	ref, _ := l.sess.LastRecordedTurn()
	if err := l.feedback.VoteOnce(use, verdict, snap.Request.Messages[snap.LastTurn].Content, ref.Digest); err != nil {
		return nil, "", err
	}
	delete(l.recent, name)
	msg := fmt.Sprintf("Recorded %s · %s@%s", verdict, name, use.Version)
	if l.reviewRoot != "" && verdict != "irrelevant" {
		kind := curation.Negative
		if verdict == "helpful" {
			kind = curation.Helpful
		}
		if err := curation.Append(cmp.Or(l.curationRoot, l.reviewRoot), l.workspace, l.sess.ID(), ref, kind, name, use.Version, verdict, strings.Join(fields[3:], " ")); err != nil {
			msg += " · curation warning: " + err.Error()
		}
	}
	if verdict != "stale" && verdict != "misleading" {
		return nil, msg, nil
	}
	// An older unreviewed proposal for this skill may predate the correction.
	if l.cancel != nil {
		if err := l.cancelWork(); err != nil {
			return nil, msg, err
		}
		msg += " · canceled earlier review"
	}
	saved, err := l.storedReview()
	if err != nil {
		return nil, msg, err
	}
	var kept []learn.Review
	for _, r := range saved.Items() {
		if r.Candidate != nil && r.Candidate.SkillName == name {
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) != len(saved.Items()) || l.ready != nil && l.ready.SkillName == name {
		if err := l.replaceQueue(learn.Queue(kept)); err != nil {
			return nil, msg, err
		}
		msg += " · superseded previous suggestion"
	}
	l.focus = "User reports " + name + " " + verdict + ". Check the actual evidence against this skill; preserve validated steps. Skip if the correction is not supported."
	if len(fields) > 3 && l.cfg.Auto != nil && *l.cfg.Auto && l.ready == nil {
		if r, err := l.storedReview(); err != nil {
			return nil, msg, err
		} else if r != nil && r.State != "skipped" {
			return nil, msg + " · " + l.status(r), nil
		}
		return l.job(ctx, snap, l.mode(), strings.Join(fields[3:], " "), false, name), msg, nil
	}
	return nil, msg + " · use /learn with a verified observation to revise", nil
}

func (l *learningController) restoreRecent() {
	if l == nil || l.feedback == nil {
		return
	}
	_, uses := l.sess.LastRecordedTurn()
	l.recent = make(map[string]skill.Use)
	for _, u := range uses {
		if u.Version != "" {
			l.recent[u.Name] = u
		}
	}
}

func (l *learningController) tagApplied(p *learn.Proposal, result *learn.ApplyResult) error {
	if l == nil || l.reviewRoot == "" || (p.Action != "create" && p.Action != "merge") {
		return nil
	}
	r, err := l.storedReview()
	if err != nil {
		return err
	}
	if r == nil || r.State != "pending" || r.Candidate == nil || !r.Candidate.SameDraft(p) {
		return fmt.Errorf("no matching checkpoint")
	}
	if r.Organize {
		return nil
	}
	// Never use the newest turn to label a delayed review. For an older
	// checkpoint only use the live reference if the entire snapshot matches.
	if r.Turn.Seq == 0 && !r.Turn.Interrupted && l.sess.LearningSnapshot().Digest() == r.Digest {
		r.Turn, _ = l.sess.LastRecordedTurn()
	}
	var warnings []error
	if err := l.feedback.RecordCorrection(l.sess.ID(), p, result, false); err != nil {
		warnings = append(warnings, err)
	}
	for _, ref := range r.References() {
		// Approving a local lesson does not endorse the unfinished trajectory.
		if ref.StepLimited || ref.Interrupted || ref.Seq == 0 {
			continue
		}
		if err := curation.Append(cmp.Or(l.curationRoot, l.reviewRoot), l.workspace, l.sess.ID(), ref, curation.Positive, p.SkillName, result.Revision, "", ""); err != nil {
			warnings = append(warnings, err)
		}
	}
	return errors.Join(warnings...)
}
