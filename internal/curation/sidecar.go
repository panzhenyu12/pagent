// Package curation links private, append-only labels to immutable session turns.
package curation

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/panzhenyu12/pagent/internal/agent"
)

const (
	Positive = "curated_positive"
	Helpful  = "feedback_helpful"
	Negative = "feedback_negative"
)

type Label struct {
	SchemaVersion int       `json:"schema_version"`
	Timestamp     time.Time `json:"ts"`
	WorkspaceHash string    `json:"workspace_hash"`
	SessionID     string    `json:"session_id"`
	Kind          string    `json:"label"`
	TurnStart     uint64    `json:"turn_start"`
	TurnEnd       uint64    `json:"turn_end"`
	MsgCount      int       `json:"msg_count"`
	Digest        string    `json:"digest"`
	SkillName     string    `json:"skill_name,omitempty"`
	SkillVersion  string    `json:"skill_version,omitempty"`
	Verdict       string    `json:"verdict,omitempty"`
	NoteHash      string    `json:"note_hash,omitempty"`
}

func WorkspaceHash(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(real))), nil
}

var (
	validHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
	validID   = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,159}$`)
)

func (l Label) valid() bool {
	if l.SchemaVersion != 1 || l.Timestamp.IsZero() || !validHash.MatchString(l.WorkspaceHash) || !validID.MatchString(l.SessionID) || l.TurnStart == 0 || l.TurnEnd != l.TurnStart || l.MsgCount < 1 || !validHash.MatchString(l.Digest) {
		return false
	}
	if l.NoteHash != "" && !validHash.MatchString(l.NoteHash) || l.SkillName != "" && !validID.MatchString(l.SkillName) || l.SkillVersion != "" && !validID.MatchString(l.SkillVersion) {
		return false
	}
	switch l.Kind {
	case Positive:
		return l.Verdict == ""
	case Helpful:
		return l.Verdict == "helpful"
	case Negative:
		return l.Verdict == "misleading" || l.Verdict == "stale"
	}
	return false
}

// Private directories must not be symlinks, even for read-only exports.
func privateDir(path string, create bool) error {
	if create {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("expected private curation directory (0700)")
	}
	return nil
}

func openLog(root, hash, id string, write bool) (*os.File, error) {
	if root == "" || !validHash.MatchString(hash) || !validID.MatchString(id) {
		return nil, errors.New("invalid curation reference")
	}
	if write {
		if err := os.MkdirAll(root, 0700); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid learn directory")
	}
	base := filepath.Join(root, ".curation")
	dir := filepath.Join(base, hash)
	for _, path := range []string{base, dir} {
		if err := privateDir(path, write); err != nil {
			return nil, err
		}
	}
	flags, lock := os.O_RDONLY, syscall.LOCK_SH
	if write {
		flags, lock = os.O_CREATE|os.O_APPEND|os.O_RDWR, syscall.LOCK_EX
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && (!st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Nlink != 1) {
		err = errors.New("expected private curation file (0600, single link)")
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), lock)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func Append(root, workspace, id string, ref agent.TurnRef, kind, name, version, verdict, note string) error {
	hash, err := WorkspaceHash(workspace)
	if err != nil {
		return err
	}
	l := Label{SchemaVersion: 1, Timestamp: time.Now().UTC(), WorkspaceHash: hash, SessionID: id, Kind: kind, TurnStart: ref.Seq, TurnEnd: ref.Seq, MsgCount: ref.Count, Digest: ref.Digest, SkillName: name, SkillVersion: version, Verdict: verdict}
	if strings.TrimSpace(note) != "" {
		l.NoteHash = fmt.Sprintf("%x", sha256.Sum256([]byte(note)))
	}
	if !l.valid() {
		return errors.New("no valid saved turn or curation metadata")
	}
	f, err := openLog(root, hash, id, true)
	if err != nil {
		return err
	}
	defer f.Close()
	// Do not truncate or splice an interrupted append.
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if size > 0 {
		var tail [1]byte
		if _, err = f.ReadAt(tail[:], size-1); err != nil {
			return err
		}
		if tail[0] != '\n' {
			return errors.New("incomplete curation log")
		}
	}
	if err = json.NewEncoder(f).Encode(l); err != nil {
		return err
	}
	return f.Sync()
}

func Load(root, hash, id string) ([]Label, error) {
	f, err := openLog(root, hash, id, false)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var labels []Label
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var l Label
		if json.Unmarshal(scanner.Bytes(), &l) != nil || !l.valid() || l.WorkspaceHash != hash || l.SessionID != id {
			return nil, errors.New("invalid curation log")
		}
		labels = append(labels, l)
	}
	return labels, scanner.Err()
}

// Automatic session directories use the first 16 bytes of the workspace hash.
// Explicit -in files outside this tree are bound by session ID AND digest.
func WorkspaceKeys(root, prefix string) ([]string, error) {
	dir := filepath.Join(root, ".curation")
	if err := privateDir(dir, false); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && validHash.MatchString(e.Name()) && strings.HasPrefix(e.Name(), prefix) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
