package learn

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// One atomic queue per saved conversation. The transcript stays in the
// session log. Never persist incomplete model output or raw provider errors.
type Review struct {
	Organize                bool `json:",omitempty"`
	State                   string
	Failure                 string `json:",omitempty"`
	Turn                    agent.TurnRef
	Mode                    Mode
	Automatic               bool
	Target, Focus, Guidance string
	Count                   int
	Digest                  string
	Usage                   provider.NormalizedUsage
	RetryLimit              int
	Candidate               *Proposal
	// Origins aligns with verified edits (or contributing drafts for create).
	Origins       []agent.TurnRef `json:",omitempty"`
	EvidenceStart int             `json:",omitempty"`
	More          []Review        `json:"-"`
}

// Only locally defined stage labels may reach the checkpoint. Provider
// errors and malformed model output can contain private data.
type reviewError struct {
	error
	stage string
}

func (e *reviewError) Unwrap() error { return e.error }

func failedAt(stage string, err error) error {
	var inner *reviewError
	if errors.As(err, &inner) {
		stage += " / " + inner.stage
	}
	return &reviewError{err, stage}
}

func FailureStage(err error) string {
	var issue *reviewError
	if errors.As(err, &issue) {
		return issue.stage
	}
	return "review"
}

// Private merge metadata must survive restart, but must never be accepted
// through Proposal's model-facing JSON decoder.
type reviewDisk struct {
	Memory maintenance
	Review
	Queue                                   []reviewDisk `json:",omitempty"`
	Blocked, Source, Header, Path           string
	Hash, History                           [sha256.Size]byte
	Notes                                   []ChangeNote
	Checks                                  []Check
	Retryable                               *bool
	Disputed                                bool `json:",omitempty"`
	OriginalLines, NewLines, Added, Removed int
	Diff                                    []string
}

type ReviewFile struct {
	path string
}

func NewReviewFile(root, workspace, session string) (*ReviewFile, error) {
	if root == "" || session == "" {
		return nil, nil
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(real+"\x00"+session)))
	return &ReviewFile{filepath.Join(root, ".reviews", key+".json")}, nil
}

func (f *ReviewFile) checkDir() error {
	info, err := os.Lstat(filepath.Dir(f.path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected a private learning review directory (0700)")
	}
	return nil
}

func (f *ReviewFile) Load() (*Review, error) {
	if f == nil {
		return nil, nil
	}
	if err := f.checkDir(); err != nil {
		return nil, err
	}
	raw, err := readLocal(f.path)
	if err != nil || raw == "" {
		return nil, err
	}
	var d reviewDisk
	invalid := fmt.Errorf("invalid learning checkpoint; check local review storage")
	if err = json.Unmarshal([]byte(raw), &d); err != nil {
		return nil, invalid
	}
	if err = d.restore(); err != nil {
		return nil, err
	}
	for i := range d.Queue {
		item := &d.Queue[i]
		if len(item.Queue) != 0 || item.restore() != nil {
			return nil, invalid
		}
		d.More = append(d.More, item.Review)
	}
	root := filepath.Dir(filepath.Dir(f.path))
	var remaining []Review
	for _, r := range d.Items() {
		if !r.alreadyMerged(root) {
			remaining = append(remaining, r)
		}
	}
	if len(remaining) == 1+len(d.More) {
		return &d.Review, nil
	}
	return Queue(remaining), nil
}
func (d *reviewDisk) restore() error {
	invalid := errors.New("invalid learning checkpoint; check local review storage")
	if d.EvidenceStart < 0 || d.EvidenceStart > d.Count || (d.Mode != Context && d.Mode != Independent) || d.Count < 0 || d.Digest == "" {
		return invalid
	}
	switch d.State {
	case "running", "queued", "truncated", "failed", "canceled", "skipped":
		if d.Candidate != nil {
			return invalid
		}
	case "pending", "conflict":
		p := d.Candidate
		if p == nil || !validSlugRe.MatchString(p.SkillName) || (p.Action != "merge" && p.Action != "create") || (d.State == "conflict") != (d.Blocked != "") || (p.Action == "merge") != (d.Path != "") {
			return invalid
		}
		p.memory = d.Memory
		p.Checks = d.Checks
		p.retryable = d.Retryable
		p.disputed = d.Disputed
		p.Blocked, p.source, p.header, p.sourcePath = d.Blocked, d.Source, d.Header, d.Path
		p.sourceHash, p.sourceHistory, p.prepared, p.notes = d.Hash, d.History, p.Action == "merge", d.Notes
		p.ExistingLines, p.NewLines, p.LinesAdded, p.LinesRemoved, p.DiffPreview = d.OriginalLines, d.NewLines, d.Added, d.Removed, d.Diff
	default:
		return invalid
	}
	return nil
}

func (f *ReviewFile) Save(r *Review) error {
	if f == nil {
		return nil
	}
	if err := f.checkDir(); err != nil {
		return err
	}
	if r == nil {
		return replaceLocal(f.path, "")
	}
	d, err := encodeReview(r)
	if err != nil {
		return err
	}
	for i := range r.More {
		child, err := encodeReview(&r.More[i])
		if err != nil {
			return err
		}
		d.Queue = append(d.Queue, child)
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return replaceLocal(f.path, string(data)+"\n")
}

func encodeReview(r *Review) (reviewDisk, error) {
	d := reviewDisk{Review: *r}
	if p := r.Candidate; p != nil {
		if p.restore != nil {
			return d, errors.New("cannot checkpoint a rollback")
		}
		candidate := *p
		candidate.Suggestions = nil
		candidate.Effects, candidate.Outcomes, candidate.Local = nil, nil, nil
		// Keep conflict details for review, without duplicating raw evidence.
		candidate.Changes = append([]Change(nil), p.Changes...)
		for i := range candidate.Changes {
			candidate.Changes[i].Quote = ""
		}
		d.Candidate = &candidate
		d.Memory = p.memory
		d.Checks = p.Checks
		d.Retryable = p.retryable
		d.Disputed = p.disputed
		d.Blocked, d.Source, d.Header, d.Path = p.Blocked, p.source, p.header, p.sourcePath
		d.Hash, d.History, d.Notes = p.sourceHash, p.sourceHistory, p.notes
		d.OriginalLines, d.NewLines, d.Added, d.Removed, d.Diff = p.ExistingLines, p.NewLines, p.LinesAdded, p.LinesRemoved, p.DiffPreview
	}
	return d, nil
}

// Identify an automatic commit across the two atomic writes (version journal
// then checkpoint cleanup). Never label a later manual confirmation as automatic.
func (r Review) autoSource() string {
	p := r.Candidate
	id := sha256.Sum256([]byte(r.Digest + "\x00" + p.Body() + "\x00" + string(p.sourceHistory[:])))
	return fmt.Sprintf("auto-merge/%x", id[:12])
}

func (r Review) ApplyAutomatic(root, cases string) (*ApplyResult, error) {
	if r.State != "pending" || !r.Automatic || r.Digest == "" || !r.Candidate.PrivateMerge(root) {
		return nil, errors.New("expected a verified private merge")
	}
	proposal := *r.Candidate
	proposal.source = r.autoSource()
	return Apply(root, cases, &proposal)
}

func (r Review) alreadyMerged(root string) bool {
	if !r.Automatic || r.State != "pending" || !r.Candidate.PrivateMerge(root) {
		return false
	}
	name := r.Candidate.SkillName
	journal, err := readJournal(filepath.Join(root, name, historyFile), name)
	if err != nil {
		return false
	}
	source := r.autoSource()
	for _, v := range journal.Versions {
		if v.Source == source {
			return true
		}
	}
	return false
}
