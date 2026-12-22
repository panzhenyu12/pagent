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

// One pending proposal per saved conversation. The transcript stays in the
// session log. Never persist incomplete model output or raw provider errors.
type Review struct {
	State                   string
	Turn                    agent.TurnRef
	Mode                    Mode
	Automatic               bool
	Target, Focus, Guidance string
	Count                   int
	Digest                  string
	Usage                   provider.NormalizedUsage
	RetryLimit              int
	Candidate               *Proposal
}

// Private merge metadata must survive restart, but must never be accepted
// through Proposal's model-facing JSON decoder.
type reviewDisk struct {
	Review
	Blocked, Source, Header, Path           string
	Hash, History                           [sha256.Size]byte
	Notes                                   []ChangeNote
	Checks                                  []Check
	Retryable                               *bool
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
	if err = json.Unmarshal([]byte(raw), &d); err != nil || (d.Mode != Context && d.Mode != Independent) || d.Count < 0 || d.Digest == "" {
		return nil, invalid
	}
	switch d.State {
	case "running", "truncated", "failed", "canceled", "skipped":
		if d.Candidate != nil {
			return nil, invalid
		}
	case "pending", "conflict":
		p := d.Candidate
		if p == nil || !validSlugRe.MatchString(p.SkillName) || (p.Action != "merge" && p.Action != "create") || (d.State == "conflict") != (d.Blocked != "") || (p.Action == "merge") != (d.Path != "") {
			return nil, invalid
		}
		p.Checks = d.Checks
		p.retryable = d.Retryable
		p.Blocked, p.source, p.header, p.sourcePath = d.Blocked, d.Source, d.Header, d.Path
		p.sourceHash, p.sourceHistory, p.prepared, p.notes = d.Hash, d.History, p.Action == "merge", d.Notes
		p.ExistingLines, p.NewLines, p.LinesAdded, p.LinesRemoved, p.DiffPreview = d.OriginalLines, d.NewLines, d.Added, d.Removed, d.Diff
	default:
		return nil, invalid
	}
	return &d.Review, nil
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
	d := reviewDisk{Review: *r}
	if p := r.Candidate; p != nil {
		if p.restore != nil {
			return errors.New("cannot checkpoint a rollback")
		}
		candidate := *p
		// Keep conflict details for review, without duplicating raw evidence.
		candidate.Changes = append([]Change(nil), p.Changes...)
		for i := range candidate.Changes {
			candidate.Changes[i].Quote = ""
		}
		d.Candidate = &candidate
		d.Checks = p.Checks
		d.Retryable = p.retryable
		d.Blocked, d.Source, d.Header, d.Path = p.Blocked, p.source, p.header, p.sourcePath
		d.Hash, d.History, d.Notes = p.sourceHash, p.sourceHistory, p.notes
		d.OriginalLines, d.NewLines, d.Added, d.Removed, d.Diff = p.ExistingLines, p.NewLines, p.LinesAdded, p.LinesRemoved, p.DiffPreview
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return replaceLocal(f.path, string(data)+"\n")
}
