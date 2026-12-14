package tool

import (
	"fmt"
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

	rel, err := filepath.Rel(absRoot, candidate)
	if err != nil {
		return "", fmt.Errorf("invalid path %q: %w", relPath, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace root", relPath)
	}
	return candidate, nil
}
