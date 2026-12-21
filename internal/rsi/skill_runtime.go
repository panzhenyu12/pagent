package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/harness/substrate"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// A trusted seed can introduce a skill into an older incumbent. Neither
// the destination nor the catalog metadata is chosen by the mentor.
func (r *round) skillSource() (string, error) {
	name := r.opt.Skill
	if !splitName.MatchString(name) {
		return "", fmt.Errorf("invalid skill")
	}
	root, folder := r.inc, "harness/skills"
	path := skillPath(name)
	listing, err := gitRead(root, "ls-tree", "--name-only", "HEAD", "--", path)
	if err != nil {
		return "", err
	}
	if listing == "" {
		root, folder = r.engine, "eval/skill-seeds"
		if root == "" {
			return "", fmt.Errorf("no skill seed tree")
		}
		path = filepath.Join(folder, name, "SKILL.md")
	}
	raw, err := gitRead(root, "show", "HEAD:"+path)
	if err != nil {
		return "", fmt.Errorf("missing skill or seed for %s", name)
	}
	if _, _, err := skillParts(raw); err != nil {
		return "", err
	}
	if err := checkCatalog(root, folder, name); err != nil {
		return "", err
	}
	return raw, nil
}

func checkCatalog(root, folder, name string) error {
	catalog, err := skill.Discover(root, folder)
	if err != nil {
		return err
	}
	for _, s := range catalog {
		if s.Name == name && s.RelPath == filepath.Join(folder, name, "SKILL.md") && s.Description != "" {
			return nil
		}
	}
	return fmt.Errorf("skill %s is missing, shadowed or has mismatched metadata", name)
}

func writeSkill(dir, name string, data []byte) error {
	if !splitName.MatchString(name) {
		return fmt.Errorf("invalid skill path")
	}
	parent := filepath.Join(dir, "harness")
	for _, part := range []string{"skills", name} {
		if fi, err := os.Lstat(parent); err != nil || !fi.IsDir() {
			return fmt.Errorf("unsafe skill parent")
		}
		parent = filepath.Join(parent, part)
		if err := os.Mkdir(parent, 0755); err != nil && !os.IsExist(err) {
			return err
		}
	}
	if fi, err := os.Lstat(parent); err != nil || !fi.IsDir() {
		return fmt.Errorf("unsafe skill directory")
	}
	target := filepath.Join(parent, "SKILL.md")
	if _, err := os.Lstat(target); os.IsNotExist(err) {
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		if _, err = f.Write(data); err != nil {
			f.Close()
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
	} else if err = writeEdit(dir, skillPath(name), data); err != nil {
		return err
	}
	return checkCatalog(dir, "harness/skills", name)
}

// Keep worktree paths and machine identifiers out of measured skill output.
func evaluationReader(root string, skills []skill.Skill) tool.ToolDef {
	def := substrate.ReadSkill(skill.NewCatalog(skills), []string{filepath.Join(root, "skills")})
	read := def.Handler
	def.Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
		result, err := read(ctx, args)
		if err != nil {
			return "", err
		}
		title, rest, ok := strings.Cut(result, "\n")
		source, body, found := strings.Cut(rest, "\n\n")
		if !ok || !found || !strings.HasPrefix(source, "# Source: ") {
			return "", fmt.Errorf("malformed skill response")
		}
		return title + "\n\n" + body, nil
	}
	return def
}
