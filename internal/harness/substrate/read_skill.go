// Package substrate contains trusted adapters used by the kernel, not by
// editable hooks. It has no global catalog or filesystem authority of its own.
package substrate

import (
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// ReadSkill consults the live catalog so /learn updates are immediately visible.
// Only the configured skill roots are trusted, never an arbitrary model path.
func ReadSkill(catalog *skill.Catalog, roots []string) tool.ToolDef {
	return tool.NewReadSkillTool(func(name string) (string, bool) {
		s, ok := catalog.Get(name)
		if !ok {
			return "", false
		}
		return tool.CheckedSkillPath(s.AbsPath, roots)
	}, catalog.Names)
}
