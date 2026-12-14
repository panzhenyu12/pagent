package tool

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resolveSafePath 将模型传入的相对路径锚定到 rootDir 内，防止 "../" 或绝对路径逃逸。
// 若 relPath 为空或 "."，返回 rootDir 本身。
func resolveSafePath(rootDir, relPath string) (string, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", fmt.Errorf("resolve root dir: %w", err)
	}
	absRoot = filepath.Clean(absRoot)

	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || trimmed == "." {
		return absRoot, nil
	}

	var candidate string
	if filepath.IsAbs(trimmed) {
		candidate = filepath.Clean(trimmed)
	} else {
		candidate = filepath.Clean(filepath.Join(absRoot, trimmed))
	}

	// Resolve existing symlinks (or the parent for a new file) before the
	// containment check, so a workspace symlink cannot escape the root.
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}
	resolvedCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("resolve path %q: %w", relPath, err)
		}
		// For a new target, resolve the nearest existing ancestor. This also
		// catches an existing symlink before a not-yet-created descendant.
		var suffix []string
		probe := candidate
		for {
			suffix = append(suffix, filepath.Base(probe))
			probe = filepath.Dir(probe)
			resolvedProbe, probeErr := filepath.EvalSymlinks(probe)
			if probeErr == nil {
				resolvedCandidate = resolvedProbe
				for i := len(suffix) - 1; i >= 0; i-- {
					resolvedCandidate = filepath.Join(resolvedCandidate, suffix[i])
				}
				break
			}
			if !os.IsNotExist(probeErr) || probe == filepath.Dir(probe) {
				return "", fmt.Errorf("resolve path %q: %w", relPath, probeErr)
			}
		}
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedCandidate)
	if err != nil {
		return "", fmt.Errorf("invalid path %q: %w", relPath, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace root", relPath)
	}
	return candidate, nil
}
