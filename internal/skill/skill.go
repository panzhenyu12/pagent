package skill

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

//go:embed guide/SKILL.md
var Guide string

// WithGuide keeps the built-in guide out of the writable library.
func WithGuide(items []Skill) []Skill {
	name, description, topic, _ := ParseFrontmatter(Guide)
	for _, s := range items {
		if s.Name == name {
			return items
		}
	}
	out := append([]Skill{{Name: name, Description: description, Topic: topic, Scope: "builtin", RelPath: "builtin"}}, items...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Skill 描述一个采用渐进式披露（Progressive Disclosure）的 Markdown 技能包。
// 启动期仅加载元数据（Name / Description / Topic / RelPath）注入 SystemPrompt 索引；
// 真正命中任务时再由模型通过 read_skill(name) 读取指南，并按需读取操作主题。
type Skill struct {
	Scope       string // assigned by discovery, never by the Skill document
	Name        string
	Description string
	Topic       string
	RelPath     string // 相对于 workspace root 的路径（全局 skill 则显示 ~/.config/... 或绝对路径）
	AbsPath     string
	Project     *Skill // project copy hidden by a personal override, not proof of ancestry
}

// Location omits private directory names when listing managed Skills.
func (s Skill) Location() string {
	if s.Scope != "" && s.Scope != "project" {
		return s.Scope
	}
	return s.RelPath
}

// Catalog 持有当前已发现技能的并发安全索引，供只读 read_skill 工具与 /learn 热更新共享。
type Catalog struct {
	mu     sync.RWMutex
	skills []Skill
	byName map[string]Skill
}

// NewCatalog 创建技能索引快照。
func NewCatalog(initial []Skill) *Catalog {
	c := &Catalog{}
	c.Replace(initial)
	return c
}

// Replace 原子替换索引中的技能列表（自动按 Name 稳定排序以保护 Prefix Cache）。
func (c *Catalog) Replace(skills []Skill) {
	cp := make([]Skill, len(skills))
	copy(cp, skills)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Name < cp[j].Name
	})
	idx := make(map[string]Skill, len(cp))
	for _, s := range cp {
		idx[s.Name] = s
	}
	c.mu.Lock()
	c.skills = cp
	c.byName = idx
	c.mu.Unlock()
}

// List 返回按 Name 稳定排序的技能快照副本。
func (c *Catalog) List() []Skill {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cp := make([]Skill, len(c.skills))
	copy(cp, c.skills)
	return cp
}

// Get 按精确技能名查找技能元数据。
func (c *Catalog) Get(name string) (Skill, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.byName[strings.TrimSpace(name)]
	return s, ok
}

// Names 返回已按字母序排列的所有技能名。
func (c *Catalog) Names() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, len(c.skills))
	for i, s := range c.skills {
		out[i] = s.Name
	}
	return out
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
			if !entry.IsDir() || entry.Name() == "_archive" || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			skillFile := filepath.Join(base, entry.Name(), "SKILL.md")
			// Match the read_skill boundary during metadata discovery too.
			if fi, err := os.Lstat(skillFile); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			raw, err := os.ReadFile(skillFile)
			if err != nil {
				continue // 非技能目录直接跳过
			}
			name, desc, topic, ok := ParseFrontmatter(string(raw))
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
			if err != nil || strings.HasPrefix(rel, "..") {
				rel = skillFile
			}
			skills = append(skills, Skill{
				Name:        name,
				Description: desc,
				Topic:       topic,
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
	b.WriteString("Use read_skill(name) or read_file on a workspace path when relevant. Reconsider the index as new evidence clarifies the task. Check applicability before using a method.\n")
	for _, s := range skills {
		if s.Scope == "shared" {
			fmt.Fprintf(&b, "- %s (shared): %s\n", s.Name, s.Description)
		} else if filepath.IsAbs(s.RelPath) {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
		} else {
			fmt.Fprintf(&b, "- %s (%s): %s\n", s.Name, s.RelPath, s.Description)
		}
	}
	return b.String()
}

// ParseFrontmatter 提取 Markdown 顶部的 YAML frontmatter（--- ... ---）中的 name、description 与可选 topic。
// 支持单行标量以及多行 folded/literal 块（> / >- / | / |-）。
func ParseFrontmatter(content string) (name, description, topic string, ok bool) {
	trimmed := strings.TrimPrefix(content, "\ufeff")
	if !strings.HasPrefix(trimmed, "---\n") && !strings.HasPrefix(trimmed, "---\r\n") {
		return "", "", "", false
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", "", "", false
	}

	for i := 1; i < endIdx; i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		k, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if v == ">" || v == ">-" || v == "|" || v == "|-" {
			var blockLines []string
			for j := i + 1; j < endIdx; j++ {
				next := lines[j]
				if strings.TrimSpace(next) == "" {
					blockLines = append(blockLines, "")
					i = j
					continue
				}
				if !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
					break
				}
				blockLines = append(blockLines, strings.TrimSpace(next))
				i = j
			}
			if strings.HasPrefix(v, ">") {
				v = strings.TrimSpace(strings.Join(blockLines, " "))
			} else {
				v = strings.TrimSpace(strings.Join(blockLines, "\n"))
			}
		} else {
			v = strings.Trim(v, `"'`)
		}
		switch k {
		case "name":
			name = v
		case "description":
			description = v
		case "topic":
			topic = v
		}
	}
	if description == "" {
		return "", "", "", false
	}
	return name, description, topic, true
}
