package rsi

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDetachedReviewAndFastForward(t *testing.T) {
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := gitRead(dir, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(out)
	}
	write := func(dir, name, text string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir string) string {
		git(dir, "add", ".")
		git(dir, "-c", "user.name=Offline", "-c", "user.email=offline@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
		return git(dir, "rev-parse", "HEAD")
	}
	git(root, "init", "-q", "-b", "main")
	const pipeline = hookDir + "/pipeline.go"
	write(root, pipeline, "package hooks\nfunc NewPipeline() Pipeline {return NoopPipeline{}}")
	write(root, hookDir+"/contract.go", "package hooks")
	write(root, "internal/harness/gatetests/safe_test.go", "package safe")
	write(root, "go.mod", "module example.com/test")
	base := commit(root)
	dir := filepath.Join(t.TempDir(), "trial")
	if err := CreateCandidate(root, dir, base); err != nil {
		t.Fatal(err)
	}
	write(dir, pipeline, `package hooks
 type advice struct{}
 func NewPipeline()Pipeline{return &advice{}}
 func(advice) BeforeComplete()CompleteAdvice{return CompleteAdvice{BouncePrompt:"verify"}}
 func(advice) BeforeCompact()CompactAdvice{return CompactAdvice{}}
 func(unused) BeforeModelCall()ModelCallAdvice{return ModelCallAdvice{AppendUserNotes:"unused"}}
 `)
	write(dir, "harness/system_prompt.md", "prompt")
	write(dir, "harness/config.json", "{}")
	write(dir, "harness/skills/demo/SKILL.md", "docs")
	head := commit(dir)
	c, err := InspectCandidate(root, base, head)
	if err != nil || !slices.Equal(c.Components, []string{"config", "skill", "prompt", "control_flow", "context_mgmt"}) || !slices.Equal(c.Added, []string{"BeforeComplete"}) {
		t.Fatal(c, err)
	}
	if FastForward(root, c) == nil {
		t.Fatal("main branch moved")
	}
	git(root, "switch", "-qc", "pzy/evolve/test")
	write(root, "notes", "dirty")
	if FastForward(root, c) == nil {
		t.Fatal("ignored dirty tree")
	}
	if err := os.Remove(filepath.Join(root, "notes")); err != nil {
		t.Fatal(err)
	}
	if err := FastForward(root, c); err != nil {
		t.Fatal(err)
	}
	if git(root, "rev-parse", "HEAD") != head || FastForward(root, c) == nil {
		t.Fatal("wrong or stale fast-forward")
	}
	write(dir, pipeline, "package hooks\nimport \"os\"")
	bad := commit(dir)
	if _, err := InspectCandidate(root, head, bad); err == nil {
		t.Fatal("forbidden import")
	}
	git(dir, "rm", "-q", "internal/harness/gatetests/safe_test.go")
	frozen := commit(dir)
	if _, err := InspectCandidate(root, head, frozen); err == nil || !strings.Contains(err.Error(), "frozen path") {
		t.Fatal(err)
	}
	if _, err := InspectCandidate(root, head, base); err == nil {
		t.Fatal("rollback")
	}
	if _, err := InspectCandidate(root, head, head); err == nil {
		t.Fatal("empty candidate")
	}
	if _, err := InspectCandidate(root, "not-a-ref", head); err == nil {
		t.Fatal("bad base")
	}
	if _, err := InspectCandidate(root, head, "not-a-ref"); err == nil {
		t.Fatal("bad candidate")
	}
	if err := CreateCandidate(root, dir, "not-a-ref"); err == nil {
		t.Fatal("bad worktree ref")
	}
	if _, err := tree(root, "not-a-ref"); err == nil {
		t.Fatal("bad tree")
	}
	if _, err := readHooks(root, map[string]blob{pipeline: {oid: "unknown"}}); err == nil {
		t.Fatal("bad blob")
	}
	git(dir, "switch", "--detach", head)
	write(dir, hookDir+"/helper.go", "package hooks\nfunc helper(){}")
	helper := commit(dir)
	if tag, err := InspectCandidate(root, head, helper); err != nil || !slices.Equal(tag.Components, []string{"hooks"}) || tag.Novel(nil) {
		t.Fatal(tag, err)
	}
	if err := FastForward(root, Changes{Base: head, Head: "HEAD"}); err == nil {
		t.Fatal("allowed non-exact revision")
	}
	if err := FastForward(root, Changes{Base: head, Head: frozen}); err == nil {
		t.Fatal("frozen change")
	}
	git(dir, "-c", "user.name=Offline", "-c", "user.email=offline@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "empty")
	if _, err := InspectCandidate(root, helper, git(dir, "rev-parse", "HEAD")); err == nil {
		t.Fatal("empty diff")
	}
	git(dir, "update-index", "--chmod=+x", pipeline)
	git(dir, "-c", "user.name=Offline", "-c", "user.email=offline@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "mode")
	if _, err := InspectCandidate(root, helper, git(dir, "rev-parse", "HEAD")); err == nil {
		t.Fatal("executable candidate")
	}
}
