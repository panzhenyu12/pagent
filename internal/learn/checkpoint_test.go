package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewPreservesMergeAndVersionGuards(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	prop := patchProposal(t, root, Context, true, correction)
	file, err := NewReviewFile(root, root, "saved")
	if err != nil {
		t.Fatal(err)
	}
	r := &Review{State: "pending", Mode: Context, Digest: "id", Candidate: prop}
	if err := file.Save(r); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{file.path: 0600, filepath.Dir(file.path): 0700} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != mode {
			t.Fatal("unexpected permissions", st, err)
		}
	}
	if strings.Contains(readVersion(t, file.path), proof) || prop.Changes[0].Quote != proof {
		t.Fatal("copied raw evidence or changed original")
	}
	restored, err := file.Load()
	if err != nil || restored.Candidate == nil || !strings.Contains(FormatPreview(restored.Candidate, ""), "logs[2]") {
		t.Fatal(restored, err)
	}
	saveVersion(t, root, "", restored.Candidate, 2)
	if _, err := Apply(root, "", restored.Candidate); err == nil {
		t.Fatal("accepted stale review")
	}
	other, err := NewReviewFile(root, t.TempDir(), "saved")
	if err != nil || other.path == file.path {
		t.Fatal("workspace collision")
	}
	if err := file.Save(nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Load(); err == nil {
		t.Fatal("accepted corrupt state")
	}
}

func TestReviewConflictStaysBlocked(t *testing.T) {
	root := t.TempDir()
	saveVersion(t, root, "", initial(), 1)
	change := correction
	change.Quote = "unsupported claim"
	prop := patchProposal(t, root, Context, true, change)
	file, err := NewReviewFile(root, root, "session")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Save(&Review{State: "conflict", Mode: Context, Digest: "digest", Candidate: prop}); err != nil {
		t.Fatal(err)
	}
	r, err := file.Load()
	if err != nil || r.Candidate.Blocked == "" || !strings.Contains(FormatPreview(r.Candidate, ""), change.Text) {
		t.Fatal(r, err)
	}
	if _, err := Apply(root, "", r.Candidate); err == nil {
		t.Fatal("applied a conflict")
	}
}

func TestLongSkillCanReceiveAnIncrementalCorrection(t *testing.T) {
	root := t.TempDir()
	p := initial()
	p.MarkdownBody += "\n" + strings.Repeat("现有步骤\n", 5000)
	saveVersion(t, root, "", p, 1)
	prop := patchProposal(t, root, Context, true, correction)
	if prop.Blocked != "" || !strings.Contains(prop.MarkdownBody, correction.Text) || !strings.HasSuffix(prop.MarkdownBody, strings.TrimSpace(strings.Repeat("现有步骤\n", 5000))) {
		t.Fatal("partial merge")
	}
}
