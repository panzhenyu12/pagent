package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// NewRGSearchTool 构造 rg_search：只读 ripgrep 检索，路径锚定在 rootDir 内。
func NewRGSearchTool(rootDir string) ToolDef {
	return NewRGSearchToolWithGuard(rootDir, DefaultOutputGuardConfig())
}

// NewRGSearchToolWithGuard sizes the suggested read_file page to leave one
// line for its header. Very long lines can still hit the independent byte cap.
func NewRGSearchToolWithGuard(rootDir string, cfg OutputGuardConfig) ToolDef {
	pageSize := max(1, min(maxReadFileLines, cfg.withDefaults().MaxLines-1))
	return ToolDef{
		Name:        "rg_search",
		Description: "Search files under the workspace root with ripgrep; returns file:line:match.",
		RiskLevel:   RiskReadOnly,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "Regular expression pattern to search for."},
				"path": {"type": "string", "description": "Relative file or directory to search (default \".\")."},
				"max_results": {"type": "integer", "description": "Max matches per file (default 50, capped at 200)."}
			},
			"required": ["pattern"]
		}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Pattern    string `json:"pattern"`
				Path       string `json:"path"`
				MaxResults int    `json:"max_results"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.Pattern) == "" {
				return "", fmt.Errorf("pattern is required")
			}
			if in.Path == "" {
				in.Path = "."
			}
			if in.MaxResults <= 0 {
				in.MaxResults = 50
			}
			if in.MaxResults > 200 {
				in.MaxResults = 200
			}
			target, err := resolveSafePath(rootDir, in.Path)
			if err != nil {
				return "", err
			}

			// "--" 终止选项解析，防止以 "-" 开头的 pattern 被当成 flag。
			// Probe one extra matching line per file. NUL terminates the path even
			// when the filename or the matched text contains colons.
			cmd := exec.CommandContext(ctx, "rg", "--no-config", "--line-number", "--no-heading", "--color=never",
				"--with-filename", "--null", "--max-count", strconv.Itoa(in.MaxResults+1), "--", in.Pattern, target)
			out, err := cmd.Output()
			if err != nil {
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
					return "no matches found", nil // exit 1 = 无匹配，不是错误
				}
				if ctx.Err() != nil {
					return "", fmt.Errorf("rg canceled: %w", ctx.Err())
				}
				if exitErr != nil {
					return "", fmt.Errorf("rg failed: %w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
				}
				return "", fmt.Errorf("rg failed: %w", err)
			}

			// 去掉绝对前缀，仅向模型暴露相对路径。
			absRoot, err := filepath.Abs(rootDir)
			if err != nil {
				return "", fmt.Errorf("resolve root dir: %w", err)
			}
			return formatRGMatches(string(out), absRoot, target, in.MaxResults, pageSize), nil
		},
	}
}

// formatRGMatches preserves rg's usual single-file and directory formats.
// Put notices first so OutputGuard's head preview keeps the continuation hints.
func formatRGMatches(raw, root, target string, limit, pageSize int) string {
	var body, hints strings.Builder
	counts := make(map[string]int)
	prefix := strings.TrimSuffix(filepath.Clean(root), string(filepath.Separator)) + string(filepath.Separator)
	for raw != "" {
		path, rest, ok := strings.Cut(raw, "\x00")
		if !ok {
			// rg may emit a plain diagnostic for a binary file.
			body.WriteString(strings.ReplaceAll(raw, prefix, ""))
			break
		}
		var line string
		line, raw, _ = strings.Cut(rest, "\n")
		rel := strings.TrimPrefix(path, prefix)
		counts[path]++
		if counts[path] > limit {
			lineNo, _, _ := strings.Cut(line, ":")
			if start, err := strconv.Atoi(lineNo); err == nil {
				fmt.Fprintf(&hints, "read_file(path=%q, start_line=%d, end_line=%d)\n", rel, start, start+pageSize-1)
				continue
			}
		}
		if path != target {
			body.WriteString(rel)
			body.WriteByte(':')
		}
		if prefix != string(filepath.Separator) {
			line = strings.ReplaceAll(line, prefix, "")
		}
		body.WriteString(line)
		body.WriteByte('\n')
	}
	result := strings.TrimSpace(body.String())
	if hints.Len() == 0 {
		return result
	}
	return fmt.Sprintf("[rg_search truncated: first %d matching lines/file. Resume at first omitted match and continue to EOF if needed.]\n%s%s", limit, hints.String(), result)
}
