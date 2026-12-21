package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

func startDaily(t *testing.T, root string) (*agent.Session, *sessionPicker, *tool.ArtifactStore, *agent.SessionStore) {
	t.Helper()
	store, id, picker, err := openCLISession(root, "", true)
	if err != nil {
		t.Fatal(err)
	}
	art, err := tool.NewPersistentArtifactStore(agent.ArtifactDir(store.Path()))
	if err != nil {
		t.Fatal(err)
	}
	s, err := agent.NewSession(agent.SessionConfig{Provider: stubProvider{"mock", "local"}, ID: id, Store: store, Artifacts: art})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, picker, art, store
}

func TestExplicitSessionCannotBypassDailyLock(t *testing.T) {
	store, _, err := agent.NewDailyStore(filepath.Join(t.TempDir(), "daily"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if other, _, _, err := openCLISession(".", store.Path(), false); err == nil {
		other.Close()
		t.Fatal("second writer acquired daily session")
	}
}

func TestAutoSessionPolicy(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	if store, _, p, err := openCLISession(root, "", false); err != nil || store != nil || p != nil {
		t.Fatal("disabled session persisted")
	}
	path := filepath.Join(home, "manual.jsonl")
	store, _, p, err := openCLISession(root, path, true)
	if err != nil || store.Path() != path || p != nil {
		t.Fatal("explicit path must win")
	}
	store.Close()
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Fatal("unexpected auto session directory")
	}
	s, p, _, store := startDaily(t, root)
	for path, want := range map[string]os.FileMode{store.Path(): 0600, p.dir: 0700, agent.ArtifactDir(store.Path()): 0700} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Fatalf("permissions on %s: %v %v", path, fi, err)
		}
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if dir, err := agent.SessionsDir(alias); err != nil || dir != p.dir {
		t.Fatal("root alias split")
	}
	if dir, err := agent.SessionsDir(home); err != nil || dir == p.dir {
		t.Fatal("workspaces not isolated")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(p.dir); err != nil || len(files) != 0 {
		t.Fatalf("idle session left files: %v %v", files, err)
	}
}

func TestSessionSwitchRestoresSnapshotArtifactsAndTurns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	a, _, aArt, log := startDaily(t, root)
	handle, err := aArt.Save("test", "saved artifact")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunTurn(context.Background(), "private text"); err != nil {
		t.Fatal(err)
	}
	a.RecordUsage(provider.NormalizedUsage{CacheRead: 13})
	if err := log.Append(agent.SessionEvent{Type: agent.EventStep, Step: &agent.StepTrace{Usage: provider.NormalizedUsage{Output: 7}}}); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(agent.SessionEvent{Type: agent.EventSnapshot, Snapshot: a.History()}); err != nil {
		t.Fatal(err)
	}
	b, p, bArt, bLog := startDaily(t, root)
	b.SetApprovalMode(agent.ModeYOLO)
	if err := b.ResumeDaily(a.ID()); err == nil {
		t.Fatal("resumed a live session")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	m := newTUIModel(tuiConfig{sess: b, picker: p, rootDir: root})
	m.cmdHistory = []string{"previous prompt"}
	m.handleSlashCommand("/sessions")
	if text := m.blocks[len(m.blocks)-1].text; !strings.Contains(text, a.ID()) || strings.Contains(text, "private text") {
		t.Fatal(text)
	}
	// Adding a newer session must not change the meaning of the displayed number.
	startDaily(t, root)
	m.handleSlashCommand("/sessions 1")
	if b.ID() != a.ID() || len(b.History()) != 2 || b.History()[0].Content != "private text" || len(m.cmdHistory) != 0 || len(m.blocks) != 1 {
		t.Fatalf("resume failed: %+v", m.blocks)
	}
	if b.TotalUsage().CacheRead != 13 || b.TotalUsage().Output != 7 || b.ApprovalMode() != agent.ModeAsk {
		t.Fatal("usage or mode was not restored safely")
	}
	if _, steps := b.UsageSnapshot(); len(steps) == 0 || steps[len(steps)-1].Output != 7 || turnUsage(steps).CacheRead != 0 {
		t.Fatalf("resumed steps missing or contain auxiliary usage: %+v", steps)
	}
	if got, err := bArt.ReadLines(handle, 1, 1); err != nil || !strings.Contains(got, "saved artifact") {
		t.Fatal(got, err)
	}
	if _, err := os.Stat(bLog.Path()); !os.IsNotExist(err) {
		t.Fatal("empty log left behind")
	}
	if _, err := b.RunTurn(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	events, err := agent.LoadAllSessionEvents(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Turn == nil || last.Turn.Seq != 2 {
		t.Fatalf("incorrect turn: %+v", last)
	}
}

func TestBadResumeLeavesLiveSessionIntact(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, p, art, log := startDaily(t, t.TempDir())
	original := s.ID()
	if _, err := s.RunTurn(context.Background(), "stay"); err != nil {
		t.Fatal(err)
	}
	id := "sess_20261221_120000_00000000"
	path := filepath.Join(p.dir, id+".jsonl")
	if err := os.WriteFile(path, []byte("bad\n{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	linkID := "sess_20261221_120000_11111111"
	if err := os.Symlink(path, filepath.Join(p.dir, linkID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"1", "../" + id, linkID, id} {
		if _, _, err := p.command(s, []string{arg}); err == nil {
			t.Fatal("unexpected success", arg)
		}
	}
	if s.ID() != original || s.History()[0].Content != "stay" || art.Dir() != agent.ArtifactDir(log.Path()) {
		t.Fatal("old session changed")
	}
	if _, err := s.RunTurn(context.Background(), "still working"); err != nil {
		t.Fatal(err)
	}
}
