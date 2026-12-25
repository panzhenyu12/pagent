package learn

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/skill"
)

// Store each accepted upstream snapshot once, outside the model-facing Skill.
// The path fingerprint prevents a different project with a same-name package
// from becoming the upstream of a shared Skill.
type projectBase struct {
	Since    int    `json:"since"`
	Source   string `json:"source"`
	PathID   string `json:"path_id"`
	Markdown string `json:"markdown"`
}

func newProjectBase(path, md string) projectBase {
	return projectBase{Source: filepath.Base(filepath.Dir(path)) + "/SKILL.md", PathID: skill.Revision([]byte(filepath.Clean(path))), Markdown: md}
}

func (b projectBase) revision() string { return skill.Revision([]byte(b.Markdown)) }

func (j *journal) recordBase(b projectBase) {
	b.Since = len(j.Versions)
	j.Bases = append(j.Bases, b)
}

// Follow the restored parent rather than the version preceding a rollback.
func (j journal) baseAt(n int) *projectBase {
	if len(j.Bases) == 0 {
		return nil
	}
	for i := len(j.Bases) - 1; n > 0 && i >= 0; {
		if j.Bases[i].Since > n {
			i--
			continue
		}
		if j.Bases[i].Since == n {
			return &j.Bases[i]
		}
		if from := j.Versions[n-1].From; from > 0 && from < n {
			n = from
		} else {
			n--
		}
	}
	return nil
}

func projectCopy(s skill.Skill) (projectBase, error) {
	md, err := readLocal(s.AbsPath)
	if err != nil {
		return projectBase{}, err
	}
	name, _, _, ok := skill.ParseFrontmatter(md)
	if name == "" {
		name = filepath.Base(filepath.Dir(s.AbsPath))
	}
	if !ok || name != s.Name {
		return projectBase{}, fmt.Errorf("project Skill %q missing or renamed; refresh the catalog", s.Name)
	}
	return newProjectBase(s.AbsPath, md), nil
}

// SkillInfo is for local inventory only, never part of the system prompt.
type SkillInfo struct {
	Version, Kind, Source, Status string
	Update                        bool
}

func InspectSkill(s skill.Skill) (SkillInfo, error) {
	if s.Scope == "builtin" {
		return SkillInfo{Kind: "builtin", Version: skill.Revision([]byte(skill.Guide)), Source: s.Scope}, nil
	}
	if s.Scope == "project" {
		b, err := projectCopy(s)
		if err != nil {
			return SkillInfo{}, err
		}
		label := s.RelPath
		if filepath.IsAbs(label) || label == "" {
			label = b.Source
		}
		return SkillInfo{Kind: "external", Version: b.revision(), Source: label}, nil
	}
	info := SkillInfo{Kind: "personal", Version: "local", Source: s.Location()}
	j, err := readJournal(filepath.Join(filepath.Dir(s.AbsPath), historyFile), s.Name)
	if err != nil {
		return info, err
	}
	if n := len(j.Versions); n > 0 {
		md, err := readLocal(s.AbsPath)
		if err != nil {
			return info, err
		}
		if j.Versions[n-1].Content.Markdown == md {
			info.Version = fmt.Sprintf("v%d", n)
		}
	}
	base := j.baseAt(len(j.Versions))
	if base == nil {
		if s.Project != nil {
			project, err := projectCopy(*s.Project)
			if err != nil {
				return info, err
			}
			info.Status = "unlinked " + project.Source + "@" + project.revision()
		}
		return info, nil
	}
	info.Kind = "derived"
	info.Source = base.Source + "@" + base.revision()
	if s.Project == nil {
		info.Status = "unavailable"
		return info, nil
	}
	latest, err := projectCopy(*s.Project)
	if err != nil {
		return info, err
	}
	switch {
	case base.PathID != latest.PathID:
		info.Status = "different source"
	case base.Markdown == latest.Markdown:
		info.Status = "current"
	default:
		info.Update = true
		info.Status = "update " + latest.revision()
	}
	return info, nil
}

// LinkProject backfills pre-lineage histories only on explicit confirmation.
// A name collision alone is never evidence of a common ancestor.
func LinkProject(root, cases string, s skill.Skill, apply bool) (string, error) {
	if s.Scope != "workspace" || s.Project == nil || !validSlugRe.MatchString(s.Name) {
		return "", fmt.Errorf("expected a workspace override of a project Skill")
	}
	if apply {
		lock, err := lockLibrary(root, true)
		if err != nil {
			return "", err
		}
		defer lock.Close()
	}
	st, err := openExisting(root, cases, s.Name, apply)
	if err != nil {
		return "", err
	}
	defer st.lock.Close()
	j := &st.journal
	if len(j.Bases) > 0 {
		return "", fmt.Errorf("project ancestry already recorded")
	}
	base, err := projectCopy(*s.Project)
	if err != nil {
		return "", err
	}
	if len(j.Versions) == 0 || j.Versions[0].Action != "merge" || !strings.HasPrefix(j.Versions[0].Content.Markdown, base.Markdown) {
		return "", fmt.Errorf("cannot establish original project bytes in the first merge; no link made")
	}
	summary := fmt.Sprintf("%s v1 ← %s@%s · %d revisions unchanged", s.Name, base.Source, base.revision(), len(j.Versions))
	if !apply {
		return "Preview · " + summary + " · use -apply to confirm", nil
	}
	base.Since = 1
	j.Bases = []projectBase{base}
	if err := st.writeHistory(); err != nil {
		return "", err
	}
	return summary, nil
}
