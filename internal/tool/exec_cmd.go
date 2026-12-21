package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/panzhenyu12/pagent/internal/childenv"
)

// maxExecOutputBytes 限制单次 exec 缓存在内存中的最大输出字节数（2 MB），
// 防止死循环刷屏命令在进入 OutputGuard 之前就把进程内存打爆（OOM）。
const maxExecOutputBytes = 2 << 20

// limitedBuffer 是并发安全的有界输出缓冲区（stdout 和 stderr 可能并行写入）。
type limitedBuffer struct {
	mu      sync.Mutex
	max     int
	buf     bytes.Buffer
	dropped int64
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	remain := b.max - b.buf.Len()
	if remain > 0 {
		if len(p) <= remain {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remain])
			b.dropped += int64(len(p) - remain)
		}
	} else {
		b.dropped += int64(len(p))
	}
	// 返回 len(p) 避免触发子进程 SIGPIPE 误报错，仅丢弃超出上限的字节并记录计数
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := b.buf.String()
	if b.dropped > 0 {
		out += fmt.Sprintf("\n[exec output capped at %d bytes; dropped %d additional bytes]", b.max, b.dropped)
	}
	return out
}

// NewExecTool 构造 exec：在工作区内执行 shell 命令；
// 使用独立进程组（Setpgid）确保超时时连同子进程树一起强杀，且用有界缓冲防 OOM。
func NewExecTool(rootDir string) ToolDef {
	return ToolDef{
		Name:        "exec",
		Description: "Run a shell command inside the workspace and return exit_code plus combined output.",
		RiskLevel:   RiskDangerous,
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
			cmd.Env = childenv.Public()
			cmd.Dir = dir
			// 放入独立进程组，超时/取消时向整个进程组 (-pid) 发送 SIGKILL，防止后台子进程继承管道导致阻塞。
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error {
				if cmd.Process != nil {
					return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				}
				return nil
			}
			cmd.WaitDelay = 2 * time.Second

			outBuf := &limitedBuffer{max: maxExecOutputBytes}
			cmd.Stdout = outBuf
			cmd.Stderr = outBuf

			err = cmd.Run()
			out := outBuf.String()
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
			return "exit_code: 0\n" + out, nil
		},
	}
}
