package rsi

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func gitRead(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(b), nil
}
func resolve(root, ref string) (string, error) {
	id, err := gitRead(root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(id), err
}

// CreateCandidate checks out a detached tree; no shared branch moves.
func CreateCandidate(root, dir, base string) error {
	id, err := resolve(root, base)
	if err != nil {
		return err
	}
	path, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	_, err = gitRead(root, "worktree", "add", "--detach", "--", path, id)
	return err
}

type blob struct{ mode, oid string }

func tree(root, id string) (map[string]blob, error) {
	raw, err := gitRead(root, "ls-tree", "--full-tree", "-rz", id)
	if err != nil {
		return nil, err
	}
	files := make(map[string]blob)
	for _, line := range strings.Split(raw, "\x00") {
		if line == "" {
			continue
		}
		meta, name, ok := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("malformed Git tree")
		}
		files[name] = blob{fields[0], fields[2]}
	}
	return files, nil
}

func readHooks(root string, files map[string]blob) (hookSource, error) {
	var h hookSource
	var names []string
	for name := range files {
		if filepath.Dir(name) == hookDir && editable(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		code, err := gitRead(root, "cat-file", "blob", files[name].oid)
		if err != nil {
			return h, err
		}
		if problems := lintGo(name, []byte(code)); len(problems) > 0 {
			return h, fmt.Errorf("%s", problems[0])
		}
		if err := h.parse(name, []byte(code)); err != nil {
			return h, err
		}
	}
	return h, nil
}

// InspectCandidate compares object IDs and modes for the entire committed
// tree, including deletions. Git rename settings and dirty checkouts cannot
// hide changes to the kernel, evaluator, tests, or toolchain.
func InspectCandidate(root, base, head string) (Changes, error) {
	var c Changes
	a, err := resolve(root, base)
	if err != nil {
		return c, err
	}
	b, err := resolve(root, head)
	if err != nil {
		return c, err
	}
	if _, err = gitRead(root, "merge-base", "--is-ancestor", a, b); err != nil || a == b {
		return c, fmt.Errorf("expected a new descendant of the trusted base")
	}
	c.Base, c.Head = a, b
	before, err := tree(root, a)
	if err != nil {
		return c, err
	}
	after, err := tree(root, b)
	if err != nil {
		return c, err
	}
	var changed []string
	for name, f := range before {
		if after[name] != f {
			changed = append(changed, name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	if len(changed) == 0 {
		return c, fmt.Errorf("empty change")
	}
	hooksChanged := false
	for _, name := range changed {
		if err := c.tagPath(name); err != nil {
			return c, err
		}
		if f, ok := after[name]; ok && f.mode != "100644" {
			return c, fmt.Errorf("unexpected mode for %s", name)
		}
		if filepath.Dir(name) == hookDir {
			hooksChanged = true
		}
	}
	if hooksChanged {
		old, err := readHooks(root, before)
		if err != nil {
			return c, err
		}
		next, err := readHooks(root, after)
		if err != nil {
			return c, err
		}
		c.tagHooks(old, next)
		if len(c.Components) == 0 {
			c.Components = []string{"hooks"}
		}
	}
	return c, nil
}

// FastForward is intentionally not exposed by readjudicate. A caller must
// supply the exact reviewed commit IDs and a clean, dedicated evolution tree.
func FastForward(root string, c Changes) error {
	branch, err := gitRead(root, "symbolic-ref", "--short", "HEAD")
	if err != nil || !strings.HasPrefix(branch, "pzy/evolve/") {
		return fmt.Errorf("expected a pzy/evolve/* worktree")
	}
	current, err := resolve(root, "HEAD")
	if err != nil || current != c.Base {
		return fmt.Errorf("stale base")
	}
	dirty, err := gitRead(root, "status", "--porcelain")
	if err != nil || dirty != "" {
		return fmt.Errorf("dirty worktree")
	}
	checked, err := InspectCandidate(root, c.Base, c.Head)
	if err != nil {
		return err
	}
	if checked.Head != c.Head {
		return fmt.Errorf("expected exact candidate commit")
	}
	_, err = gitRead(root, "merge", "--ff-only", "--no-edit", checked.Head)
	return err
}
