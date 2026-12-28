package learn

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/panzhenyu12/pagent/internal/skill"
)

// SharedDir is a sibling of .workspaces. A legacy global root is never
// implicitly published, even when it contains previously learned Skills.
func SharedDir(private string) string {
	parent := filepath.Dir(private)
	if filepath.Base(parent) != ".workspaces" {
		return ""
	}
	return filepath.Join(filepath.Dir(parent), ".shared")
}

func sharedSource(root, name, path string) bool {
	shared := SharedDir(root)
	return shared != "" && path == filepath.Join(shared, name, "SKILL.md")
}

// Destination follows the source frozen at review time, never a scope or
// path supplied by the model. New drafts always start in the private store.
func (p *Proposal) Destination(root, cases string) (string, string) {
	if sharedSource(root, p.SkillName, p.sourcePath) {
		return SharedDir(root), SharedDir(cases)
	}
	return root, cases
}

// Disabled entries still own their history even when omitted from discovery.
func versionDirs(root, cases, name string) (string, string) {
	if shared := SharedDir(root); shared != "" && validSlugRe.MatchString(name) {
		if _, err := os.Lstat(filepath.Join(root, name)); os.IsNotExist(err) {
			if _, err := os.Lstat(filepath.Join(shared, name)); err == nil {
				return shared, SharedDir(cases)
			}
		}
	}
	return root, cases
}

// Serialize scope changes against ordinary per-Skill commits. A directory
// rename would otherwise let a pending write recreate the previous path.
func lockLibrary(root string, exclusive bool) (*os.File, error) {
	base := filepath.Dir(filepath.Dir(root))
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	return lockDirectory(base, exclusive)
}

// ManageLibrary runs offline. Only the user can change visibility. A move
// keeps the journal and all cases together. Legacy import copies only the
// active snapshot and preserves the old library as a separate backup.
func ManageLibrary(root, cases, action, name string, apply bool) (string, error) {
	shared := SharedDir(root)
	if shared == "" || !validSlugRe.MatchString(name) {
		return "", fmt.Errorf("expected a workspace library and a skill name")
	}
	from, fromCases, to, toCases := root, cases, shared, SharedDir(cases)
	switch action {
	case "share":
	case "unshare":
		from, fromCases, to, toCases = to, toCases, root, cases
	case "import":
		from, fromCases = filepath.Dir(filepath.Dir(root)), filepath.Dir(filepath.Dir(cases))
		to, toCases = root, cases
	default:
		return "", fmt.Errorf("expected share, unshare or import")
	}
	if apply {
		lock, err := lockLibrary(root, true)
		if err != nil {
			return "", err
		}
		defer lock.Close()
	}
	src, err := openExisting(from, fromCases, name, apply)
	if err != nil {
		return "", err
	}
	defer src.lock.Close()
	n, _, _, ok := skill.ParseFrontmatter(src.current.Markdown)
	if !ok || n != name {
		return "", fmt.Errorf("expected active personal skill %q", name)
	}
	dest := filepath.Join(to, name)
	if _, err := os.Lstat(dest); err == nil {
		if action == "import" {
			dst, err := openStore(to, toCases, name, false)
			if err != nil {
				return "", err
			}
			defer dst.lock.Close()
			old, current := src.journal.Versions, dst.journal.Versions
			if reflect.DeepEqual(src.current, dst.current) ||
				len(old) > 0 && len(current) >= len(old) && !src.external() && !dst.external() && reflect.DeepEqual(old, current[:len(old)]) {
				return fmt.Sprintf("%s already present · kept workspace v%d", name, len(current)), nil
			}
		}
		return "", fmt.Errorf("destination already exists for %q, no changes made", name)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if action == "import" {
		if _, err := os.Lstat(filepath.Join(shared, name)); !os.IsNotExist(err) {
			return "", fmt.Errorf("cannot import over shared skill %q", name)
		}
	}
	caseFile := filepath.Join(toCases, name+".json")
	if _, err := os.Lstat(caseFile); !os.IsNotExist(err) {
		return "", fmt.Errorf("cannot replace destination case for %q", name)
	}
	description := "current snapshot and cases only · private to this workspace"
	if action != "import" {
		description = fmt.Sprintf("entire history (%d versions), upstream snapshots and cases · ", len(src.journal.Versions))
		if action == "share" {
			description += "visible to all workspaces"
		} else {
			description += "private to this workspace"
		}
	}
	summary := fmt.Sprintf("%s %s · %s", action, name, description)
	if !apply {
		return "Preview · " + summary + " · use -apply to confirm", nil
	}
	if err := publishLibrarySkill(src, name, action, to, caseFile); err != nil {
		return "", err
	}
	return summary, nil
}

func publishLibrarySkill(src *store, name, action, to, caseFile string) error {
	dest := filepath.Join(to, name)
	if err := os.MkdirAll(to, 0700); err != nil {
		return err
	}
	dir := filepath.Dir(src.active)
	var err error
	if action == "import" {
		dir, err = os.MkdirTemp(to, ".import-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		next := store{history: filepath.Join(dir, historyFile), journal: journal{Name: name}}
		next.journal.add("import", "local", 0, nil, src.current)
		if parent := src.journal.baseAt(len(src.journal.Versions)); parent != nil {
			next.journal.recordBase(*parent)
		}
		if err = next.writeHistory(); err != nil {
			return err
		}
		if err = replaceLocal(filepath.Join(dir, "SKILL.md"), src.current.Markdown); err != nil {
			return err
		}
	}
	if src.current.Case != "" {
		if err = replaceLocal(caseFile, src.current.Case); err != nil {
			return err
		}
	}
	if err = os.Rename(dir, dest); err != nil {
		if src.current.Case != "" {
			_ = os.Remove(caseFile)
		}
		return err
	}
	if action != "import" && src.current.Case != "" {
		if err = os.Remove(src.cases); err != nil {
			return fmt.Errorf("moved skill, clean up old case: %w", err)
		}
	}
	return nil
}

// PrivateMerge excludes new Skills, project sources, global/shared libraries,
// restores and whole-book maintenance. Apply rechecks the frozen revision.
func (p *Proposal) PrivateMerge(root string) bool {
	return p != nil && p.Action == "merge" && p.prepared && p.Blocked == "" && p.restore == nil &&
		SharedDir(root) != "" && p.sourcePath == filepath.Join(root, p.SkillName, "SKILL.md") &&
		len(p.notes) > 0 && len(p.notes) == len(p.Changes) && p.memory.Organized == "" && len(p.memory.Retire) == 0
}
