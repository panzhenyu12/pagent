package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/skill"
)

// SkillLookup 按精确技能名返回该技能 SKILL.md 的只读绝对路径（不接受任意用户输入路径）。
type SkillLookup func(name string) (absPath string, ok bool)

// SkillListNames 返回当前已发现技能的有序名称列表（用于错误提示）。
type SkillListNames func() []string

type readSkillInput struct {
	Name  string `json:"name"`
	Topic *int   `json:"topic"`
}

// NewReadSkillTool 创建只读的 read_skill 工具。
// 它严格按已注册 Skill Catalog 中的精确 name 查表读取，绝不接受任意路径，也不放宽 path_guard，
// 从而支持在任意工作目录下安全加载个人全局目录（~/.config/pagent/skills）中的技能。
func NewReadSkillTool(lookup SkillLookup, listNames SkillListNames) ToolDef {
	return ToolDef{
		Name:        "read_skill",
		Description: "Read a registered skill by exact name. If the guide lists operational references, pass topic to read one before acting.",
		RiskLevel:   RiskReadOnly,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"name": {
					"type": "string",
					"description": "Exact skill name from the Available Skills section (e.g. 'go-test-debug')."
				},
				"topic": {"type":"integer","minimum":1,"description":"Optional number from the operational reference index returned by read_skill."}
			},
			"required": ["name"],
			"additionalProperties": false
		}`),
		Handler: func(ctx context.Context, rawArgs json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var in readSkillInput
			if err := json.Unmarshal(rawArgs, &in); err != nil {
				return "", fmt.Errorf("invalid read_skill arguments: %w", err)
			}
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return "", fmt.Errorf("read_skill requires a non-empty 'name'")
			}
			if lookup == nil {
				return "", fmt.Errorf("skill catalog is not configured")
			}
			absPath, ok := lookup(name)
			if !ok {
				var available []string
				if listNames != nil {
					available = listNames()
				}
				if len(available) == 0 {
					return "", fmt.Errorf("skill %q not found (no skills currently discovered)", name)
				}
				return "", fmt.Errorf("skill %q not found; available skills: %s", name, strings.Join(available, ", "))
			}
			raw, err := os.ReadFile(absPath)
			if err != nil {
				return "", fmt.Errorf("read skill %q: %w", name, err)
			}
			guide, refs := skill.SplitReferences(string(raw))
			header := fmt.Sprintf("# Skill: %s\n# Source: %s", name, absPath)
			if len(refs) > 0 {
				header += "\n# Revision: " + skill.Revision(raw)
			}
			if in.Topic != nil {
				i := *in.Topic
				if i < 1 || i > len(refs) {
					return "", fmt.Errorf("unknown topic %d for skill %q; read the guide first", i, name)
				}
				r := refs[i-1]
				return header + "\n\n## " + r.Title + "\n\n" + r.Text, nil
			}
			return header + "\n\n" + guide + skill.ReferenceIndex(refs), nil
		},
	}
}

// CheckedSkillPath confines catalog hits to a configured <root>/<skill>/SKILL.md.
// Revalidate on every read, since a file may change after discovery.
func CheckedSkillPath(file string, roots []string) (string, bool) {
	if filepath.Base(file) != "SKILL.md" {
		return "", false
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(root, file)
		if err != nil || filepath.Dir(filepath.Dir(rel)) != "." || filepath.Dir(rel) == "." {
			continue
		}
		candidate, err := resolveSafePath(root, rel)
		if err != nil {
			continue
		}
		if fi, err := os.Lstat(candidate); err == nil && fi.Mode().IsRegular() {
			return candidate, true
		}
	}
	return "", false
}
