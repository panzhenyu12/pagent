package tool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// OutputGuardConfig 定义超长输出治理的双阈值（行数 + 字节数）与预览窗口大小。
// 双阈值缺一不可：仅有行数上限会被「单行 50KB 压缩 JSON」绕过，仅有字节上限会被大量空行刷屏。
type OutputGuardConfig struct {
	MaxLines  int // 超过此行数触发落盘折叠
	MaxBytes  int // 超过此字节数触发落盘折叠
	HeadLines int // 预览保留头部行数
	TailLines int // 预览保留尾部行数
	HeadBytes int // 单行超长时预览头部字节上限（按 UTF-8 rune 边界安全截断）
	TailBytes int // 单行超长时预览尾部字节上限（按 UTF-8 rune 边界安全截断）
}

// DefaultOutputGuardConfig 返回蓝图推荐的默认防爆窗阈值（120 行 / 12 KB）。
func DefaultOutputGuardConfig() OutputGuardConfig {
	return OutputGuardConfig{
		MaxLines:  120,
		MaxBytes:  12 * 1024,
		HeadLines: 30,
		TailLines: 20,
		HeadBytes: 3 * 1024,
		TailBytes: 2 * 1024,
	}
}

func (c OutputGuardConfig) withDefaults() OutputGuardConfig {
	d := DefaultOutputGuardConfig()
	if c.MaxLines <= 0 {
		c.MaxLines = d.MaxLines
	}
	if c.MaxBytes <= 0 {
		c.MaxBytes = d.MaxBytes
	}
	if c.HeadLines <= 0 {
		c.HeadLines = d.HeadLines
	}
	if c.TailLines <= 0 {
		c.TailLines = d.TailLines
	}
	if c.HeadBytes <= 0 {
		c.HeadBytes = d.HeadBytes
	}
	if c.TailBytes <= 0 {
		c.TailBytes = d.TailBytes
	}
	return c
}

// ArtifactStore 为单次 Session 管理超长工具输出的落盘文件。
// 对模型仅暴露不透明 artifact_id（如 art_001_a3f9c2），严禁直接暴露或接受文件路径以防路径穿越。
type ArtifactStore struct {
	dir         string
	persistent  bool
	keepOnClose bool
	mu          sync.RWMutex
	counter     int
	files       map[string]string // artifact_id -> absolute file path
}

// NewArtifactStore 创建会话级临时落盘目录（Close 时自动清理）。
func NewArtifactStore(baseDir string) (*ArtifactStore, error) {
	dir, err := os.MkdirTemp(baseDir, "pagent-artifacts-*")
	if err != nil {
		return nil, fmt.Errorf("create artifact temp dir: %w", err)
	}
	return &ArtifactStore{
		dir:   dir,
		files: make(map[string]string),
	}, nil
}

// NewPersistentArtifactStore 打开或创建与 -session 绑定的持久化落盘目录：
// 启动时扫描已有 art_*.txt 重建索引，Close 时保留目录不删除，确保断点续跑后历史 artifact_id 仍可读。
func NewPersistentArtifactStore(dir string) (*ArtifactStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("persistent artifact dir must not be empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create persistent artifact dir %q: %w", dir, err)
	}
	store := &ArtifactStore{
		dir:        dir,
		persistent: true,
		files:      make(map[string]string),
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("scan persistent artifact dir %q: %w", dir, err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		// 文件名格式：art_<NNN>_<6hex>_<tag>.txt -> artifact_id 为前 3 段 "art_<NNN>_<6hex>"
		if !strings.HasPrefix(name, "art_") || !strings.HasSuffix(name, ".txt") {
			continue
		}
		parts := strings.SplitN(strings.TrimSuffix(name, ".txt"), "_", 4)
		if len(parts) < 3 {
			continue
		}
		id := strings.Join(parts[:3], "_")
		store.files[id] = filepath.Join(dir, name)
		var seq int
		if _, scanErr := fmt.Sscanf(parts[1], "%d", &seq); scanErr == nil && seq > store.counter {
			store.counter = seq
		}
	}
	return store, nil
}

// SwitchPersistentDir keeps registered local and MCP tool closures bound to
// the same store, replacing the entire index between turns.
func (s *ArtifactStore) SwitchPersistentDir(dir string) error {
	if fi, err := os.Lstat(dir); err == nil && (!fi.IsDir() || fi.Mode().Perm()&0077 != 0) {
		return fmt.Errorf("expected private artifact directory")
	}
	next, err := NewPersistentArtifactStore(dir)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.persistent {
		return fmt.Errorf("cannot switch a temporary artifact store")
	}
	s.dir, s.files, s.counter = next.dir, next.files, next.counter
	return nil
}

// Dir 返回临时目录路径（便于调试/日志展示）。
func (s *ArtifactStore) Dir() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dir
}

// SetKeepOnClose 控制 Close 时是否保留落盘目录（eval 模式需保留原始工具输出供 Digester 排查与训练校验）。
func (s *ArtifactStore) SetKeepOnClose(keep bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.keepOnClose = keep
	s.mu.Unlock()
}

// Save 将完整输出写入临时目录，返回不透明 artifact_id。
func (s *ArtifactStore) Save(toolName, content string) (string, error) {
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])

	s.mu.Lock()
	s.counter++
	id := fmt.Sprintf("art_%03d_%s", s.counter, hex.EncodeToString(rnd[:]))
	filename := fmt.Sprintf("%s_%s.txt", id, sanitizeTag(toolName))
	dir := s.dir
	fullPath := filepath.Join(dir, filename)
	s.mu.Unlock()

	if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write artifact %s: %w", id, err)
	}

	s.mu.Lock()
	if s.dir != dir {
		s.mu.Unlock()
		return "", fmt.Errorf("artifact session changed during save")
	}
	s.files[id] = fullPath
	s.mu.Unlock()
	return id, nil
}

// BindReplayID aliases one freshly produced output within an ephemeral
// evaluation store. Neither name is ever used to construct a path.
func (s *ArtifactStore) BindReplayID(current, recorded string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	file, ok := s.files[current]
	if !ok || recorded == "" || s.persistent {
		return false
	}
	if _, exists := s.files[recorded]; exists {
		return recorded == current
	}
	s.files[recorded] = file
	return true
}

// ReadLines 按 1-based 行号区间精读已落盘的 artifact，自带单次读取行数与字节硬上限。
func (s *ArtifactStore) ReadLines(artifactID string, startLine, endLine int) (string, error) {
	const (
		maxReadLines = 120
		maxReadBytes = 12 * 1024
	)

	s.mu.RLock()
	fullPath, ok := s.files[artifactID]
	s.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("unknown artifact_id %q", artifactID)
	}

	data, err := os.ReadFile(fullPath)
	if err != nil {
		return "", fmt.Errorf("read artifact %s: %w", artifactID, err)
	}

	lines := splitLines(string(data))
	totalLines := len(lines)
	if totalLines == 0 {
		return fmt.Sprintf("[artifact %s: empty]", artifactID), nil
	}

	if startLine <= 0 {
		startLine = 1
	}
	if startLine > totalLines {
		return "", fmt.Errorf("start_line %d exceeds total_lines %d", startLine, totalLines)
	}
	if endLine <= 0 || endLine < startLine {
		endLine = startLine + maxReadLines - 1
	}
	if endLine-startLine+1 > maxReadLines {
		endLine = startLine + maxReadLines - 1
	}
	if endLine > totalLines {
		endLine = totalLines
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[artifact %s | lines %d-%d of %d]\n", artifactID, startLine, endLine, totalLines)
	bytesUsed := 0
	truncatedByBytes := false
	for ln := startLine; ln <= endLine; ln++ {
		lineText := lines[ln-1]
		if bytesUsed+len(lineText)+16 > maxReadBytes {
			// 单行过长时做 UTF-8 安全截断，确保 read_artifact 自身绝不爆窗
			remain := maxReadBytes - bytesUsed
			if remain > 64 {
				fmt.Fprintf(&b, "%d: %s ...[line truncated]\n", ln, truncateHeadUTF8(lineText, remain-32))
			}
			truncatedByBytes = true
			break
		}
		formatted := fmt.Sprintf("%d: %s\n", ln, lineText)
		b.WriteString(formatted)
		bytesUsed += len(formatted)
	}
	if truncatedByBytes {
		fmt.Fprintf(&b, "[note: output capped at %d bytes; narrow line range to inspect more]\n", maxReadBytes)
	}
	return b.String(), nil
}

// Close 清理临时目录；持久化 ArtifactStore（绑定 -session）与 KeepOnClose 开启时保留磁盘文件。
// 判定与删除都在写锁内完成，避免与并发的 SetKeepOnClose / Save 交错。
func (s *ArtifactStore) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" || s.persistent || s.keepOnClose {
		return nil
	}
	return os.RemoveAll(s.dir)
}

// WrapWithOutputGuard 是套在业务 ToolFunc 外层的防爆窗中间件。
// 未超阈值直接原样返回；超过行数或字节数阈值则落盘保存全文，并返回 UTF-8 安全的头尾预览 + 句柄提示。
func WrapWithOutputGuard(store *ArtifactStore, cfg OutputGuardConfig, toolName string, fn ToolFunc) ToolFunc {
	cfg = cfg.withDefaults()
	return func(ctx context.Context, args json.RawMessage) (string, error) {
		out, err := fn(ctx, args)
		if err != nil {
			return out, err
		}

		lines := splitLines(out)
		lineCount := len(lines)
		byteCount := len(out)
		if lineCount <= cfg.MaxLines && byteCount <= cfg.MaxBytes {
			return out, nil
		}

		artifactID, saveErr := store.Save(toolName, out)
		if saveErr != nil {
			// 即使落盘失败，也必须安全截断保护上下文窗口
			head := truncateHeadUTF8(out, cfg.HeadBytes)
			tail := truncateTailUTF8(out, cfg.TailBytes)
			return fmt.Sprintf(
				"[output truncated (%d lines, %d bytes); artifact save failed: %v]\n--- HEAD ---\n%s\n--- TAIL ---\n%s",
				lineCount, byteCount, saveErr, head, tail,
			), nil
		}

		head, tail := buildPreview(out, lines, cfg)
		return fmt.Sprintf(
			"[output truncated: total %d lines, %d bytes | saved as artifact_id=%q]\n"+
				"Use read_artifact(artifact_id=%q, start_line=..., end_line=...) to inspect specific ranges.\n\n"+
				"--- HEAD PREVIEW ---\n%s\n\n--- TAIL PREVIEW ---\n%s",
			lineCount, byteCount, artifactID, artifactID, head, tail,
		), nil
	}
}

// NewReadArtifactTool 构造配套的 read_artifact 工具，供模型按需精读被折叠的超长输出。
func NewReadArtifactTool(store *ArtifactStore) ToolDef {
	schema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"artifact_id": {
				"type": "string",
				"description": "The opaque artifact_id returned by a truncated tool output."
			},
			"start_line": {
				"type": "integer",
				"description": "1-based starting line number (default 1)."
			},
			"end_line": {
				"type": "integer",
				"description": "1-based inclusive ending line number (capped at 120 lines per call)."
			}
		},
		"required": ["artifact_id"]
	}`)

	return ToolDef{
		Name:        "read_artifact",
		Description: "Read a specific line range from a previously truncated tool output artifact.",
		RiskLevel:   RiskReadOnly,
		InputSchema: schema,
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				ArtifactID string `json:"artifact_id"`
				StartLine  int    `json:"start_line"`
				EndLine    int    `json:"end_line"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.ArtifactID) == "" {
				return "", fmt.Errorf("artifact_id is required")
			}
			return store.ReadLines(in.ArtifactID, in.StartLine, in.EndLine)
		},
	}
}

func buildPreview(raw string, lines []string, cfg OutputGuardConfig) (head string, tail string) {
	if len(lines) > cfg.HeadLines+cfg.TailLines {
		head = strings.Join(lines[:cfg.HeadLines], "\n")
		tail = strings.Join(lines[len(lines)-cfg.TailLines:], "\n")
	} else {
		head = raw
		tail = raw
	}
	head = truncateHeadUTF8(head, cfg.HeadBytes)
	tail = truncateTailUTF8(tail, cfg.TailBytes)
	return head, tail
}

// truncateHeadUTF8 在不超过 maxBytes 的前提下按 UTF-8 rune 边界安全截取前缀。
func truncateHeadUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// truncateTailUTF8 在不超过 maxBytes 的前提下按 UTF-8 rune 边界安全截取后缀。
func truncateTailUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func sanitizeTag(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "tool"
	}
	return b.String()
}

// LimitHookOutput bounds presentation text without replacing or saving over
// the original tool artifact. Truncate lines and bytes independently.
func LimitHookOutput(text string, cfg OutputGuardConfig) string {
	cfg = cfg.withDefaults()
	lines := splitLines(text)
	if len(lines) > cfg.MaxLines {
		first := (cfg.MaxLines + 1) / 2
		text = strings.Join(lines[:first], "\n")
		if tail := cfg.MaxLines - first; tail > 0 {
			text += "\n" + strings.Join(lines[len(lines)-tail:], "\n")
		}
	}
	if len(text) <= cfg.MaxBytes {
		return text
	}
	first := (cfg.MaxBytes + 1) / 2
	head := truncateHeadUTF8(text, first)
	if cfg.MaxBytes == 1 {
		return head
	}
	return head + truncateTailUTF8(text, cfg.MaxBytes-first)
}
