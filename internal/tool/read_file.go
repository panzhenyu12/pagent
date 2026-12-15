package tool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 默认单次读取 120 行；单次调用硬上限 200 行。
const maxReadFileLines, maxReadFileCap = 120, 200

// NewReadFileTool 构造 read_file：按行号区间精读文件，路径锚定在 rootDir 内。
func NewReadFileTool(rootDir string) ToolDef {
	return ToolDef{
		Name:        "read_file",
		Description: "Read a 1-based line range from a workspace file (default 120 lines, max 200).",
		RiskLevel:   RiskReadOnly,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "Relative file path to read."},
				"start_line": {"type": "integer", "description": "1-based starting line (default 1)."},
				"end_line": {"type": "integer", "description": "1-based inclusive ending line (default start_line+119, capped at 200 lines)."}
			},
			"required": ["path"]
		}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Path      string `json:"path"`
				StartLine int    `json:"start_line"`
				EndLine   int    `json:"end_line"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.Path) == "" {
				return "", fmt.Errorf("path is required")
			}
			target, err := resolveSafePath(rootDir, in.Path)
			if err != nil {
				return "", err
			}
			f, err := os.Open(target)
			if err != nil {
				return "", fmt.Errorf("read %q: %w", in.Path, err)
			}
			defer f.Close()
			total, err := countFileLines(ctx, f)
			if err != nil {
				_ = f.Close()
				return "", fmt.Errorf("read %q: %w", in.Path, err)
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				_ = f.Close()
				return "", fmt.Errorf("seek %q: %w", in.Path, err)
			}

			absRoot, err := filepath.Abs(rootDir)
			if err != nil {
				return "", fmt.Errorf("resolve root dir: %w", err)
			}
			rel := strings.TrimPrefix(filepath.ToSlash(target), filepath.ToSlash(absRoot)+"/")

			if total == 0 {
				return fmt.Sprintf("[file %s | lines 0-0 of 0]", rel), nil
			}
			if in.StartLine <= 0 {
				in.StartLine = 1
			}
			if in.StartLine > total {
				return "", fmt.Errorf("start_line %d exceeds total_lines %d", in.StartLine, total)
			}
			if in.EndLine < in.StartLine {
				in.EndLine = in.StartLine + maxReadFileLines - 1
			}
			in.EndLine = min(in.EndLine, in.StartLine+maxReadFileCap-1, total)

			var b strings.Builder
			fmt.Fprintf(&b, "[file %s | lines %d-%d of %d]\n", rel, in.StartLine, in.EndLine, total)
			scanner := bufio.NewScanner(f)
			scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			for ln := 1; scanner.Scan(); ln++ {
				if err := ctx.Err(); err != nil {
					_ = f.Close()
					return "", fmt.Errorf("read canceled: %w", err)
				}
				if ln >= in.StartLine && ln <= in.EndLine {
					fmt.Fprintf(&b, "%d: %s\n", ln, scanner.Text())
				}
				if ln >= in.EndLine {
					break
				}
			}
			if err := scanner.Err(); err != nil {
				_ = f.Close()
				return "", fmt.Errorf("read %q: %w", in.Path, err)
			}
			if err := f.Close(); err != nil {
				return "", fmt.Errorf("close %q: %w", in.Path, err)
			}
			return b.String(), nil
		},
	}
}

func countFileLines(ctx context.Context, f *os.File) (int, error) {
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	n := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n++
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	return n, nil
}
