package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// NewWriteFileTool 构造 write_file：覆盖或追加写入工作区文件，自动创建父目录。
func NewWriteFileTool(rootDir string) ToolDef {
	return ToolDef{
		Name:        "write_file",
		Description: "Write or append content to a workspace file, creating parent directories.",
		RiskLevel:   RiskSideEffect,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "Relative file path to write."},
				"content": {"type": "string", "description": "Content to write."},
				"append": {"type": "boolean", "description": "Append instead of overwrite (default false)."}
			},
			"required": ["path", "content"]
		}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Path    string `json:"path"`
				Content string `json:"content"`
				Append  bool   `json:"append"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.Path) == "" {
				return "", fmt.Errorf("path is required")
			}
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("write canceled: %w", err)
			}
			target, err := resolveSafePath(rootDir, in.Path)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", fmt.Errorf("create parent dirs: %w", err)
			}

			flags := os.O_CREATE | os.O_WRONLY
			mode := "overwrite"
			if in.Append {
				flags |= os.O_APPEND
				mode = "append"
			} else {
				flags |= os.O_TRUNC
			}
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("write canceled: %w", err)
			}
			f, err := os.OpenFile(target, flags, 0o644)
			if err != nil {
				return "", fmt.Errorf("open %q: %w", in.Path, err)
			}
			if err := ctx.Err(); err != nil {
				_ = f.Close()
				return "", fmt.Errorf("write canceled: %w", err)
			}
			n, writeErr := f.WriteString(in.Content)
			closeErr := f.Close()
			if writeErr != nil {
				return "", fmt.Errorf("write %q: %w", in.Path, writeErr)
			}
			if closeErr != nil {
				return "", fmt.Errorf("close %q: %w", in.Path, closeErr)
			}

			absRoot, err := filepath.Abs(rootDir)
			if err != nil {
				return "", fmt.Errorf("resolve root dir: %w", err)
			}
			rel := strings.TrimPrefix(filepath.ToSlash(target), filepath.ToSlash(absRoot)+"/")
			result, err := json.Marshal(struct {
				Path         string `json:"path"`
				BytesWritten int    `json:"bytes_written"`
				Mode         string `json:"mode"`
			}{filepath.ToSlash(rel), n, mode})
			if err != nil {
				return "", fmt.Errorf("encode result: %w", err)
			}
			return string(result), nil
		},
	}
}
