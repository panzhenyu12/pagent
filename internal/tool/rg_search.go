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
			cmd := exec.CommandContext(ctx, "rg", "--line-number", "--no-heading", "--color=never",
				"--max-count", strconv.Itoa(in.MaxResults), "--", in.Pattern, target)
			out, err := cmd.CombinedOutput()
			if err != nil {
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
					return "no matches found", nil // exit 1 = 无匹配，不是错误
				}
				if ctx.Err() != nil {
					return "", fmt.Errorf("rg canceled: %w", ctx.Err())
				}
				return "", fmt.Errorf("rg failed: %w: %s", err, strings.TrimSpace(string(out)))
			}

			// 去掉绝对前缀，仅向模型暴露相对路径。
			absRoot, err := filepath.Abs(rootDir)
			if err != nil {
				return "", fmt.Errorf("resolve root dir: %w", err)
			}
			result := strings.ReplaceAll(string(out), absRoot+string(filepath.Separator), "")
			return strings.TrimSpace(result), nil
		},
	}
}
