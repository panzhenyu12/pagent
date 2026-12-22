package agent

import (
	"path/filepath"
	"testing"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestRetrySnapshotAfterCompactionAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.jsonl")
	open := func() *Session {
		store, err := OpenSessionStore(path)
		if err != nil {
			t.Fatal(err)
		}
		p := newMockProvider("mock", "configured", provider.TurnResponse{Text: "one"}, provider.TurnResponse{Text: "two"}, provider.TurnResponse{Text: "three"}, provider.TurnResponse{Text: "summary"})
		s, err := NewSession(SessionConfig{Provider: p, Store: store, Compaction: CompactionConfig{KeepRecentMessages: 2}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	for _, q := range []string{"first", "second", "third"} {
		if _, err := s.RunTurn(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	original := s.LearningSnapshot()
	count, digest := len(original.Request.Messages), original.Digest()
	if result, err := s.Compact(t.Context()); err != nil || !result.Compacted {
		t.Fatal("compaction", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	got, err := s.RetrySnapshot(count, digest)
	if err != nil || got.Digest() != digest || s.LearningSnapshot().Digest() == digest {
		t.Fatal("lost or modified prefix", err)
	}
	original.Synthetic[0] = true
	if _, err := s.RetrySnapshot(count, original.Digest()); err == nil {
		t.Fatal("ignored trust label mismatch")
	}
	s.Reset()
	if _, err := s.RetrySnapshot(count, digest); err == nil {
		t.Fatal("crossed reset boundary")
	}
}
