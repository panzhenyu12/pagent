// Package substrate contains trusted adapters used by the kernel, not by
// editable hooks. It has no global catalog or filesystem authority of its own.
package substrate

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
	"strings"
)

// ReadSkill consults the live catalog so /learn updates are immediately visible.
// Only the configured skill roots are trusted, never an arbitrary model path.
func ReadSkill(catalog *skill.Catalog, roots []string) tool.ToolDef {
	def := tool.NewReadSkillTool(func(name string) (string, bool) {
		s, ok := catalog.Get(name)
		if !ok {
			return "", false
		}
		return tool.CheckedSkillPath(s.AbsPath, roots)
	}, catalog.Names)
	read := def.Handler
	def.Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
		var args struct {
			Name  string
			Topic *int
		}
		if json.Unmarshal(raw, &args) == nil {
			if s, ok := catalog.Get(strings.TrimSpace(args.Name)); ok && s.Scope == "builtin" {
				if args.Topic != nil {
					return "", fmt.Errorf("the built-in guide has no separate topics")
				}
				return "# Skill: " + s.Name + "\n# Source: builtin\n\n" + skill.Guide, ctx.Err()
			}
		}
		return read(ctx, raw)
	}
	return def
}
