package agent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SessionsDir isolates workspaces without recording their names in the directory tree.
// Resolve symlinks so that launching with an equivalent -root finds the same sessions.
func SessionsDir(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(real))
	return filepath.Join(home, ".config", "pagent", "sessions", fmt.Sprintf("%x", key[:16])), nil
}

var sessionFilename = regexp.MustCompile(`^sess_[0-9]{8}_[0-9]{6}_[0-9a-f]{8}\.jsonl$`)

type SavedSession struct {
	ID       string
	Modified time.Time
	Bytes    int64
}

// WorkspaceSessionDirs enumerates only automatic workspaces. Never recurse
// into artifact stores, trial traces or symlinked workspace directories.
func WorkspaceSessionDirs() ([]string, error) {
	dir, err := SessionsDir(".")
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(dir)
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	valid := regexp.MustCompile(`^[0-9a-f]{32}$`)
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && valid.MatchString(e.Name()) {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	return dirs, nil
}

func ArtifactDir(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".artifacts"
}

// ListSessions only reads metadata. In particular, never echo raw prompts, tool output or errors.
func ListSessions(dir string) ([]SavedSession, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SavedSession
	for _, e := range entries {
		if !sessionFilename.MatchString(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		fi, err := e.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() || fi.Size() == 0 {
			continue
		}
		out = append(out, SavedSession{strings.TrimSuffix(e.Name(), ".jsonl"), fi.ModTime(), fi.Size()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Modified.After(out[j].Modified) })
	return out, nil
}

// NewDailyStore creates a fresh log, never implicitly resuming a previous conversation.
func NewDailyStore(dir string) (*SessionStore, string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, "", err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return nil, "", fmt.Errorf("expected private session directory (0700): %s", dir)
	}
	id := generateSessionID()
	store, err := openSessionStore(filepath.Join(dir, id+".jsonl"), os.O_CREATE|os.O_EXCL, true)
	return store, id, err
}

// ResumeDaily is a single-writer operation between turns. Validate everything
// before switching the live tool bindings and releasing the previous log.
func (s *Session) ResumeDaily(id string) error {
	if s.store == nil || !s.store.daily || s.artifacts == nil {
		return fmt.Errorf("automatic sessions are disabled")
	}
	if !sessionFilename.MatchString(id + ".jsonl") {
		return fmt.Errorf("invalid session ID")
	}
	if id == s.ID() {
		return fmt.Errorf("session already active")
	}
	path := filepath.Join(filepath.Dir(s.store.Path()), id+".jsonl")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected a private regular session file")
	}
	next, err := openSessionStore(path, 0, true)
	if err != nil {
		return err
	}
	defer func() {
		if s.store != next {
			_ = next.Close()
		}
	}()
	events, seq, last, err := next.loadForResume()
	if err != nil {
		return err
	}
	restored, history, usage, origins := replayWithOrigins(events)
	if restored != id {
		return fmt.Errorf("missing or mismatched session metadata")
	}
	if err := s.artifacts.SwitchPersistentDir(ArtifactDir(path)); err != nil {
		return err
	}
	prev := s.store
	s.mu.Lock()
	s.refreshPrefixLocked()
	s.store, s.id, s.history, s.totalUsage = next, id, history, usage
	s.origins = origins
	s.turnSteps, s.lastUnfinished = last.steps, last.unfinished
	s.restoreWindowLocked(events)
	s.turnSeq.Store(seq)
	s.mu.Unlock()
	s.ResetApprovals()
	if s.ApprovalMode() == ModeYOLO || s.ApprovalMode() == ModeAuto {
		s.SetApprovalMode(ModeAsk)
	}
	_ = prev.Close()
	return nil
}
