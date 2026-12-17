package tool

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactStore_KeepOnClosePreservesFiles(t *testing.T) {
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	const content = "line1\nline2\nline3"
	id, err := store.Save("rg_search", content)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	dir := store.Dir()

	store.SetKeepOnClose(true)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("artifact dir must survive Close with KeepOnClose: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 artifact file on disk, got %d", len(entries))
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatalf("artifact file must stay readable after Close: %v", err)
	}
	if string(data) != content {
		t.Fatalf("artifact content = %q, want %q", data, content)
	}
	if id == "" {
		t.Fatal("Save returned empty artifact_id")
	}
}

func TestArtifactStore_CloseRemovesDirByDefault(t *testing.T) {
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	if _, err := store.Save("rg_search", "line1\nline2"); err != nil {
		t.Fatalf("Save: %v", err)
	}
	dir := store.Dir()

	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("artifact dir should be removed by default Close, stat err = %v", err)
	}
}
