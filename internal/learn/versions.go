package learn

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/panzhenyu12/pagent/internal/skill"
)

const historyFile = ".learn-history.json"

// A version is a complete, recoverable personal snapshot. Empty Markdown
// means explicitly disabled. History is never part of the model's index.
type snapshot struct {
	Cases    []Case `json:"cases,omitempty"`
	Markdown string `json:"markdown"`
	Case     string `json:"case,omitempty"`
}

type revision struct {
	Number  int          `json:"version"`
	At      time.Time    `json:"at"`
	Action  string       `json:"action"`
	Source  string       `json:"source"`
	From    int          `json:"restored_from,omitempty"`
	Notes   []ChangeNote `json:"changes,omitempty"`
	Content snapshot     `json:"content"`
}

type journal struct {
	Name     string        `json:"name"`
	Versions []revision    `json:"versions"`
	Checksum string        `json:"checksum"`
	Bases    []projectBase `json:"project_bases,omitempty"`
}

func (j journal) digest() string {
	j.Checksum = ""
	data, _ := json.Marshal(j)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (j *journal) add(action, source string, from int, notes []ChangeNote, content snapshot) {
	j.Versions = append(j.Versions, revision{len(j.Versions) + 1, time.Now().UTC(), action, source, from, notes, content})
}

type store struct {
	active, cases, history string
	lock                   *os.File
	journal                journal
	current                snapshot
	incoming               *projectBase
}

func readLocal(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 {
		return "", fmt.Errorf("expected nonempty regular file %s", path)
	}
	data, err := os.ReadFile(path)
	return string(data), err
}

func openStore(root, cases, name string, write bool) (*store, error) {
	if !validSlugRe.MatchString(name) || strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("invalid skill name or directory")
	}
	if write {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			return nil, err
		}
	}
	return openExisting(root, cases, name, write)
}

func lockDirectory(dir string, write bool) (*os.File, error) {
	mode := syscall.LOCK_SH
	if write {
		mode = syscall.LOCK_EX
	}
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), mode); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func openExisting(root, cases, name string, write bool) (*store, error) {
	dir, err := filepath.Abs(filepath.Join(root, name))
	if err != nil {
		return nil, err
	}
	lock, err := lockDirectory(dir, write)
	if err != nil {
		return nil, fmt.Errorf("open personal skill %q: %w", name, err)
	}
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()
	s := &store{lock: lock, active: filepath.Join(dir, "SKILL.md"), history: filepath.Join(dir, historyFile)}
	if cases != "" {
		s.cases = filepath.Join(cases, name+".json")
	}
	s.journal, err = readJournal(s.history, name)
	if err != nil {
		return nil, err
	}
	if s.current.Markdown, err = readLocal(s.active); err != nil {
		return nil, err
	}
	if s.current.Case, err = readLocal(s.cases); err != nil {
		return nil, err
	}
	s.current.Cases = s.journal.activeCases(s.current.Markdown)
	ok = true
	return s, nil
}

func readJournal(path, name string) (journal, error) {
	var j journal
	raw, err := readLocal(path)
	if err != nil {
		return j, err
	}
	j.Name = name
	if raw != "" && (json.Unmarshal([]byte(raw), &j) != nil || j.Name != name || len(j.Versions) == 0 || j.digest() != j.Checksum) {
		return journal{}, fmt.Errorf("invalid history for %q; refusing to overwrite it", name)
	}
	return j, nil
}

// The directory lock is stable across atomic file replacements.
func replaceLocal(path, data string) error {
	if data == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".learn-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s *store) writeHistory() error {
	s.journal.Checksum = s.journal.digest()
	data, err := json.Marshal(s.journal)
	if err != nil {
		return err
	}
	return replaceLocal(s.history, string(data)+"\n")
}

func (s *store) external() bool {
	v := s.journal.Versions
	if len(v) == 0 {
		return s.current.Markdown != ""
	}
	return !reflect.DeepEqual(v[len(v)-1].Content, s.current)
}

type restorePlan struct {
	before, after snapshot
	checksum      string
	from          int
	upstream      *upstreamUpdate
	inputs        []guideInput
}

// PlanRestore is read-only. Version zero denotes disabling the personal
// override. A rollback always creates a new revision at confirmation.
func PlanRestore(root, cases, name string, version int) (*Proposal, error) {
	root, cases = versionDirs(root, cases, name)
	s, err := openStore(root, cases, name, false)
	if err != nil {
		return nil, err
	}
	defer s.lock.Close()
	v := s.journal.Versions
	if version < 0 || version > len(v) {
		return nil, fmt.Errorf("unknown version %d for %s", version, name)
	}
	plan := &restorePlan{before: s.current, checksum: s.journal.Checksum, from: version}
	p := &Proposal{Action: "disable", SkillName: name, Description: "Remove the personal skill from the active index", Summary: "Keep history for later recovery", source: "manual", restore: plan, sourcePath: s.active}
	if version > 0 {
		plan.after = v[version-1].Content
		if plan.after.Markdown == "" {
			return nil, fmt.Errorf("v%d is inactive; use --disable instead", version)
		}
		n, desc, topic, ok := skill.ParseFrontmatter(plan.after.Markdown)
		if !ok || n != "" && n != name {
			return nil, fmt.Errorf("invalid skill snapshot v%d", version)
		}
		p.Action, p.Description, p.Topic = "rollback", desc, topic
		p.Summary = fmt.Sprintf("Restore v%d as a new revision, including its cases", version)
		p.MarkdownBody = stripFrontmatter(plan.after.Markdown)
		p.memory.Cases = plan.after.Cases
		if plan.after.Case != "" {
			var record struct {
				Case *LearnedCase `json:"case"`
			}
			if err := json.Unmarshal([]byte(plan.after.Case), &record); err != nil {
				return nil, err
			}
			p.AbstractCase = record.Case
		}
	} else if s.current.Markdown == "" {
		return nil, fmt.Errorf("no active personal skill %q", name)
	}
	if reflect.DeepEqual(plan.after, plan.before) && (version == 0 || s.journal.baseAt(version) == s.journal.baseAt(len(v))) {
		return nil, fmt.Errorf("v%d already active", version)
	}
	annotateMergeDiff(p, stripFrontmatter(plan.before.Markdown))
	return p, nil
}

// History reads locally, without invoking the provider or creating files.
func History(root, cases, name string, version int) (string, error) {
	root, cases = versionDirs(root, cases, name)
	s, err := openStore(root, cases, name, false)
	if err != nil {
		return "", err
	}
	defer s.lock.Close()
	v := s.journal.Versions
	if version < 0 || version > len(v) {
		return "", fmt.Errorf("unknown version %d for %s", version, name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %d versions", name, len(v))
	if s.external() {
		b.WriteString(" · local edits (will snapshot before next change)")
	}
	for i := len(v) - 1; i >= 0; i-- {
		r := v[i]
		if version > 0 && r.Number != version {
			continue
		}
		fmt.Fprintf(&b, "\nv%d · %s · %s · %s", r.Number, r.At.Format(time.RFC3339), r.Action, r.Source)
		if r.From > 0 {
			fmt.Fprintf(&b, " ← v%d", r.From)
		} else if r.Number > 1 {
			fmt.Fprintf(&b, " ← v%d", r.Number-1)
		}
		if base := s.journal.baseAt(i + 1); base != nil {
			fmt.Fprintf(&b, " · project %s@%s", base.Source, base.revision())
		}
		if i == len(v)-1 && !s.external() {
			b.WriteString(" · current")
		}
		for _, note := range r.Notes {
			fmt.Fprintf(&b, "\n  %s [%s] %s · %s", note.Kind, note.Scope, note.Reason, note.Evidence)
		}
		if version > 0 {
			b.WriteString("\n" + r.Content.Markdown + caseIndex(r.Content.Cases))
		}
	}
	return b.String(), nil
}

func nextSnapshot(s *store, p *Proposal) (snapshot, error) {
	if p.restore != nil {
		if !reflect.DeepEqual(s.current, p.restore.before) || s.journal.Checksum != p.restore.checksum {
			return snapshot{}, fmt.Errorf("skill or history changed; review the proposal again")
		}
		for _, in := range p.restore.inputs {
			current, err := readLocal(in.path)
			if err != nil || current != in.body {
				return snapshot{}, fmt.Errorf("source changed during review; run /learn --manage again")
			}
		}
		if u := p.restore.upstream; u != nil {
			current, err := readLocal(u.path)
			if err != nil || current != u.base.Markdown {
				return snapshot{}, fmt.Errorf("project changed during review; run /learn --sync again")
			}
			s.incoming = &u.base
		}
		return p.restore.after, nil
	}
	if p.Action != "create" && p.Action != "merge" || p.Action == "merge" && !p.prepared || strings.TrimSpace(p.MarkdownBody) == "" || singleLine(p.Description) == "" {
		return snapshot{}, fmt.Errorf("invalid or unreviewed proposal")
	}
	if p.sourcePath != "" {
		stamp, err := historyFingerprint(p.sourcePath)
		if err != nil || stamp != p.sourceHistory {
			return snapshot{}, fmt.Errorf("version history changed; retry /learn")
		}
		current, err := readLocal(p.sourcePath)
		if err != nil || sha256.Sum256([]byte(current)) != p.sourceHash {
			return snapshot{}, fmt.Errorf("skill changed since proposal; run /learn again")
		}
		if p.sourcePath != s.active && p.prepared {
			base := newProjectBase(p.sourcePath, current)
			s.incoming = &base
		}
	}
	source, err := filepath.Abs(p.sourcePath)
	if err != nil {
		return snapshot{}, err
	}
	if source != s.active && s.current.Markdown != "" {
		return snapshot{}, fmt.Errorf("unexpected existing skill %q; refresh and run /learn again", p.SkillName)
	}
	if s.current.Markdown == "" && len(s.journal.Versions) > 0 {
		return snapshot{}, fmt.Errorf("inactive personal skill; use --rollback to restore before learning")
	}
	next := snapshot{Markdown: renderSkill(p), Case: s.current.Case, Cases: p.memory.retained(s.current.Cases)}
	// Keep project-specific frontmatter and trigger metadata verbatim on
	// targeted updates. Only the managed timestamp changes.
	if p.header != "" {
		next.Markdown = p.header + "\n\n" + p.Body() + "\n"
	}
	if p.AbstractCase != nil && s.cases != "" && !abstractCaseContainsSecret(p.AbstractCase) {
		data, err := json.MarshalIndent(struct {
			Name    string       `json:"skill_name"`
			Topic   string       `json:"topic,omitempty"`
			Updated string       `json:"updated_at"`
			Case    *LearnedCase `json:"case"`
		}{p.SkillName, p.Topic, time.Now().UTC().Format(time.RFC3339), p.AbstractCase}, "", "  ")
		if err != nil {
			return snapshot{}, err
		}
		next.Case = string(data) + "\n"
	} else {
		for _, n := range p.notes {
			if n.Kind == "correct" {
				next.Case = ""
			}
		}
	}
	return next, nil
}

// Apply is the single commit path for both frontends and both learning modes.
func Apply(root, cases string, p *Proposal) (*ApplyResult, error) {
	if p == nil {
		return nil, fmt.Errorf("missing proposal")
	}
	if p.Blocked != "" {
		return nil, fmt.Errorf("blocked: %s", p.Blocked)
	}
	if p.Action == "skip" {
		return &ApplyResult{}, nil
	}
	if SharedDir(root) != "" {
		lock, err := lockLibrary(root, false)
		if err != nil {
			return nil, err
		}
		defer lock.Close()
	}
	target, targetCases := p.Destination(root, cases)
	if current, _ := versionDirs(root, cases, p.SkillName); target != current {
		return nil, fmt.Errorf("skill visibility changed; refresh and review again")
	}
	s, err := openStore(target, targetCases, p.SkillName, true)
	if err != nil {
		return nil, err
	}
	defer s.lock.Close()
	next, err := nextSnapshot(s, p)
	if err != nil {
		return nil, err
	}
	if s.external() {
		s.journal.add("baseline", "local", 0, nil, s.current)
		// Preserve a pre-M3h file or manual edits before any replacement.
		if err = s.writeHistory(); err != nil {
			return nil, err
		}
	}
	from := 0
	if p.restore != nil {
		from = p.restore.from
	}
	source := p.source
	if source == "" {
		source = "manual"
	}
	s.journal.add(p.Action, source, from, append(p.notes, p.memory.Notes...), next)
	if s.incoming != nil {
		s.journal.recordBase(*s.incoming)
	}
	// Publish each file atomically. If a later write fails, restore the
	// previously active pair. A crash is detected as drift on next open.
	caseChanged := s.cases != "" && next.Case != s.current.Case
	if caseChanged {
		if err = replaceLocal(s.cases, next.Case); err != nil {
			return nil, err
		}
	}
	if err = replaceLocal(s.active, next.Markdown); err == nil {
		if err = s.writeHistory(); err != nil {
			err = errors.Join(err, replaceLocal(s.active, s.current.Markdown))
		}
	}
	if err != nil {
		if caseChanged {
			err = errors.Join(err, replaceLocal(s.cases, s.current.Case))
		}
		return nil, err
	}
	result := &ApplyResult{PreviousRevision: skill.Revision([]byte(s.current.Markdown)), Revision: skill.Revision([]byte(next.Markdown)), SkillPath: s.active, Version: len(s.journal.Versions)}
	if next.Case != "" {
		result.CasePath = s.cases
	}
	return result, nil
}
