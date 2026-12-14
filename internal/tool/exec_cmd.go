package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// NewExecTool 构造 exec：在工作区内执行 shell 命令；非零退出码作为正常结果返回。
func NewExecTool(rootDir string) ToolDef {
	return ToolDef{
		Name:        "exec",
		Description: "Run a shell command inside the workspace and return exit_code plus combined output.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"command": {"type": "string", "description": "Shell command to execute via sh -c."},
				"workdir": {"type": "string", "description": "Relative working directory (default \".\")."}
			},
			"required": ["command"]
		}`),
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Command string `json:"command"`
				Workdir string `json:"workdir"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.Command) == "" {
				return "", fmt.Errorf("command is required")
			}
			if in.Workdir == "" {
				in.Workdir = "."
			}
			dir, err := resolveSafePath(rootDir, in.Workdir)
			if err != nil {
				return "", err
			}

			cmd := exec.CommandContext(ctx, "sh", "-c", in.Command)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				return "", fmt.Errorf("exec canceled: %w", ctx.Err())
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				// 非零退出码不是工具错误，交给模型读取 stderr 自行修正。
				return fmt.Sprintf("exit_code: %d\n%s", exitErr.ExitCode(), out), nil
			}
			if err != nil {
				return "", fmt.Errorf("exec failed: %w", err)
			}
			return "exit_code: 0\n" + string(out), nil
		},
	}
}
