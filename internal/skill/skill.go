package skill

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Skill 描述一个采用渐进式披露（Progressive Disclosure）的 Markdown 技能包。
// 启动期仅加载元数据（Name / Description / RelPath）注入 SystemPrompt 索引；
// 真正命中任务时再由模型通过 read_file 按需读取 SKILL.md 全文。
type Skill struct {
	Name        string
	Description string
	RelPath     string // 相对于 workspace root 的路径（模型直接传给 read_file）
	AbsPath     string
}

// Discover 扫描 rootDir 下指定目录（如 "skills"）中的所有 */SKILL.md，
// 仅解析 YAML frontmatter 中的 name 与 description，并按 Name 稳定排序以保护 Prefix Cache。
func Discover(rootDir string, dirs ...string) ([]Skill, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve root dir: %w", err)
	}
	absRoot = filepath.Clean(absRoot)

	if len(dirs) == 0 {
		dirs = []string{"skills"}
	}

	seen := make(map[string]struct{})
	var skills []Skill

	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		base := dir
		if !filepath.IsAbs(base) {
			base = filepath.Join(absRoot, base)
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read skills dir %q: %w", dir, err)
		}

		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			skillFile := filepath.Join(base, entry.Name(), "SKILL.md")
			raw, err := os.ReadFile(skillFile)
			if err != nil {
				continue // 非技能目录直接跳过
			}
			name, desc, ok := parseFrontmatter(string(raw))
			if !ok {
				continue
			}
			if name == "" {
				name = entry.Name()
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}

			rel, err := filepath.Rel(absRoot, skillFile)
			if err != nil {
				rel = skillFile
			}
			skills = append(skills, Skill{
				Name:        name,
				Description: desc,
				RelPath:     filepath.ToSlash(rel),
				AbsPath:     skillFile,
			})
		}
	}

	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})
	return skills, nil
}

// FormatPromptSection 生成拼入 SystemPrompt 末尾的轻量技能索引。
// 因输入已按 Name 稳定排序，确保每轮 SystemPrompt 字节级稳定，不破坏 Prefix Cache。
func FormatPromptSection(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Available Skills (Progressive Disclosure)\n")
	b.WriteString("When the user's request matches a skill below, call read_file on its SKILL.md path first and follow its instructions:\n")
	for _, s := range skills {
		fmt.Fprintf(&b, "- %s (%s): %s\n", s.Name, s.RelPath, s.Description)
	}
	return b.String()
}

// parseFrontmatter 提取 Markdown 顶部的 YAML frontmatter（--- ... ---）中的 name 与 description。
func parseFrontmatter(content string) (name, description string, ok bool) {
	trimmed := strings.TrimPrefix(content, "\ufeff")
	if !strings.HasPrefix(trimmed, "---\n") && !strings.HasPrefix(trimmed, "---\r\n") {
		return "", "", false
	}
	lines := strings.Split(trimmed, "\n")
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", "", false
	}

	for _, line := range lines[1:endIdx] {
		k, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "name":
			name = v
		case "description":
			description = v
		}
	}
	if description == "" {
		return "", "", false
	}
	return name, description, true
}
