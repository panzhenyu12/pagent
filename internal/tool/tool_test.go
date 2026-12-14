package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readArtifactID(t *testing.T, out string) string {
	t.Helper()
	const marker = `artifact_id="`
	i := strings.Index(out, marker)
	if i < 0 {
		t.Fatalf("artifact_id not found in output: %s", out)
	}
	rest := out[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		t.Fatalf("unterminated artifact_id in output: %s", out)
	}
	return rest[:j]
}

func TestRegistryOrderAndValidation(t *testing.T) {
	reg := NewRegistry()
	mk := func(name string) ToolDef {
		return ToolDef{
			Name:        name,
			Description: name,
			InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(context.Context, json.RawMessage) (string, error) {
				return "ok", nil
			},
		}
	}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if err := reg.Register(mk(name)); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	if got, want := strings.Join(reg.Names(), ","), "alpha,beta,gamma"; got != want {
		t.Fatalf("Names() = %q, want %q", got, want)
	}
	for i, want := range []string{"alpha", "beta", "gamma"} {
		if got := reg.Specs()[i].Name; got != want {
			t.Fatalf("Specs()[%d].Name = %q, want %q", i, got, want)
		}
	}

	if err := reg.Register(mk("alpha")); err == nil {
		t.Fatal("duplicate registration must fail")
	}
	bad := []ToolDef{
		{Name: "", InputSchema: json.RawMessage(`{"type":"object"}`), Handler: mk("x").Handler},
		{Name: "no_handler", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "bad_schema", InputSchema: json.RawMessage(`{`), Handler: mk("x").Handler},
		{Name: "empty_schema", Handler: mk("x").Handler},
	}
	for _, def := range bad {
		if err := reg.Register(def); err == nil {
			t.Fatalf("Register(%q) should fail", def.Name)
		}
	}
}

func TestOutputGuardPassThrough(t *testing.T) {
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	defer store.Close()

	fn := func(context.Context, json.RawMessage) (string, error) { return "hello\nworld", nil }
	got, err := WrapWithOutputGuard(store, DefaultOutputGuardConfig(), "echo", fn)(context.Background(), nil)
	if err != nil {
		t.Fatalf("guard returned error: %v", err)
	}
	if got != "hello\nworld" {
		t.Fatalf("pass-through = %q, want %q", got, "hello\nworld")
	}
}

func TestOutputGuardLineTruncationAndArtifactRead(t *testing.T) {
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	defer store.Close()

	raw := strings.Repeat("line\n", 500)
	fn := func(context.Context, json.RawMessage) (string, error) { return raw, nil }
	out, err := WrapWithOutputGuard(store, DefaultOutputGuardConfig(), "lines", fn)(context.Background(), nil)
	if err != nil {
		t.Fatalf("guard returned error: %v", err)
	}
	if !strings.Contains(out, "output truncated") {
		t.Fatalf("expected truncation notice, got: %s", out)
	}
	if len(out) >= len(raw) {
		t.Fatalf("truncated output (%d bytes) should be shorter than raw (%d bytes)", len(out), len(raw))
	}

	id := readArtifactID(t, out)
	rangeOut, err := store.ReadLines(id, 2, 4)
	if err != nil {
		t.Fatalf("ReadLines(%q): %v", id, err)
	}
	if !strings.Contains(rangeOut, "[artifact "+id+" | lines 2-4 of 500]") {
		t.Fatalf("unexpected artifact header: %s", rangeOut)
	}
	for _, want := range []string{"2: line", "4: line"} {
		if !strings.Contains(rangeOut, want) {
			t.Fatalf("artifact range missing %q: %s", want, rangeOut)
		}
	}
	if _, err := store.ReadLines("art_unknown", 1, 2); err == nil {
		t.Fatal("unknown artifact_id must return an error")
	}
}

func TestOutputGuardSingleLineChineseTruncation(t *testing.T) {
	store, err := NewArtifactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	defer store.Close()

	raw := "[header] " + strings.Repeat("中文测试", 6000)
	fn := func(context.Context, json.RawMessage) (string, error) { return raw, nil }
	out, err := WrapWithOutputGuard(store, DefaultOutputGuardConfig(), "chinese", fn)(context.Background(), nil)
	if err != nil {
		t.Fatalf("guard returned error: %v", err)
	}
	if !utf8.ValidString(out) {
		t.Fatal("truncated output is not valid UTF-8")
	}
	if len(out) >= len(raw) {
		t.Fatalf("truncated output (%d bytes) should be shorter than raw (%d bytes)", len(out), len(raw))
	}
	if !strings.Contains(out, "output truncated") {
		t.Fatalf("expected truncation notice, got: %s", out)
	}
	readArtifactID(t, out) // artifact_id 必须保留，供模型回读全文
}

func TestResolveSafePath(t *testing.T) {
	root := t.TempDir()
	got, err := resolveSafePath(root, "sub/file.txt")
	if err != nil {
		t.Fatalf("resolve relative path: %v", err)
	}
	if !strings.HasSuffix(got, filepath.Join("sub", "file.txt")) {
		t.Fatalf("resolved path = %q, want suffix %q", got, filepath.Join("sub", "file.txt"))
	}
	if _, err := resolveSafePath(root, "../evil.txt"); err == nil {
		t.Fatal("parent escape must be rejected")
	}
	if _, err := resolveSafePath(root, "/etc/passwd"); err == nil {
		t.Fatal("absolute path escape must be rejected")
	}
	if got, err := resolveSafePath(root, ""); err != nil || got != filepath.Clean(root) {
		t.Fatalf("empty path = (%q, %v), want (%q, nil)", got, err, filepath.Clean(root))
	}

	outside := t.TempDir()
	link := filepath.Join(root, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := resolveSafePath(root, "linked/escape.txt"); err == nil {
		t.Fatal("symlink escape must be rejected")
	}
}

func TestRGSearchTool(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep (rg) not installed in test environment")
	}
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "a.txt"), "hello world\nsecond hello\n")
	writeTestFile(t, filepath.Join(root, "sub", "b.txt"), "nothing here\n")
	writeTestFile(t, filepath.Join(root, "dash.txt"), "-n literal dash\n")
	def := NewRGSearchTool(root)
	ctx := context.Background()

	out, err := def.Handler(ctx, json.RawMessage(`{"pattern":"hello"}`))
	if err != nil {
		t.Fatalf("search hello: %v", err)
	}
	if !strings.Contains(out, "a.txt:1:hello world") || !strings.Contains(out, "a.txt:2:second hello") {
		t.Fatalf("unexpected match output: %s", out)
	}
	if strings.Contains(out, root) {
		t.Fatalf("absolute root leaked into output: %s", out)
	}

	out, err = def.Handler(ctx, json.RawMessage(`{"pattern":"zzz-not-present"}`))
	if err != nil {
		t.Fatalf("no-match search must not error: %v", err)
	}
	if out != "no matches found" {
		t.Fatalf("no-match output = %q, want %q", out, "no matches found")
	}

	out, err = def.Handler(ctx, json.RawMessage(`{"pattern":"-n"}`))
	if err != nil {
		t.Fatalf("dash-leading pattern: %v", err)
	}
	if !strings.Contains(out, "dash.txt:1:-n literal dash") {
		t.Fatalf("dash-leading pattern not treated literally: %s", out)
	}

	if _, err := def.Handler(ctx, json.RawMessage(`{"pattern":"hello","path":"../"}`)); err == nil {
		t.Fatal("path escape must be rejected")
	}
}

func TestReadFileTool(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "f.txt"),
		"line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\n")
	def := NewReadFileTool(root)
	ctx := context.Background()

	out, err := def.Handler(ctx, json.RawMessage(`{"path":"f.txt","start_line":2,"end_line":3}`))
	if err != nil {
		t.Fatalf("read_file: %v", err)
	}
	if want := "[file f.txt | lines 2-3 of 10]"; !strings.Contains(out, want) {
		t.Fatalf("missing header %q in: %s", want, out)
	}
	if !strings.Contains(out, "2: line 2") || !strings.Contains(out, "3: line 3") {
		t.Fatalf("missing requested lines: %s", out)
	}
	if strings.Contains(out, "4: line 4") {
		t.Fatalf("read past end_line: %s", out)
	}

	out, err = def.Handler(ctx, json.RawMessage(`{"path":"f.txt","start_line":5}`))
	if err != nil {
		t.Fatalf("read_file default range: %v", err)
	}
	if want := "[file f.txt | lines 5-10 of 10]"; !strings.Contains(out, want) {
		t.Fatalf("default range header %q missing: %s", want, out)
	}

	if _, err := def.Handler(ctx, json.RawMessage(`{"path":"../etc/passwd"}`)); err == nil {
		t.Fatal("path escape must be rejected")
	}
}

func TestWriteFileTool(t *testing.T) {
	root := t.TempDir()
	def := NewWriteFileTool(root)
	ctx := context.Background()

	type result struct {
		Path         string `json:"path"`
		BytesWritten int    `json:"bytes_written"`
		Mode         string `json:"mode"`
	}
	check := func(out, wantPath, wantContent string, wantBytes int, wantMode string) {
		t.Helper()
		var got result
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("result is not valid JSON: %v (%s)", err, out)
		}
		if got.Path != wantPath || got.BytesWritten != wantBytes || got.Mode != wantMode {
			t.Fatalf("result = %+v, want path=%q bytes=%d mode=%q", got, wantPath, wantBytes, wantMode)
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(wantPath)))
		if err != nil {
			t.Fatalf("read written file: %v", err)
		}
		if string(data) != wantContent {
			t.Fatalf("file content = %q, want %q", string(data), wantContent)
		}
	}

	out, err := def.Handler(ctx, json.RawMessage(`{"path":"nested/dir/f.txt","content":"hello"}`))
	if err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	check(out, "nested/dir/f.txt", "hello", 5, "overwrite")

	out, err = def.Handler(ctx, json.RawMessage(`{"path":"nested/dir/f.txt","content":" world","append":true}`))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	check(out, "nested/dir/f.txt", "hello world", 6, "append")

	if _, err := def.Handler(ctx, json.RawMessage(`{"path":"../evil.txt","content":"x"}`)); err == nil {
		t.Fatal("path escape must be rejected")
	}
}

func TestExecTool(t *testing.T) {
	root := t.TempDir()
	def := NewExecTool(root)
	ctx := context.Background()

	out, err := def.Handler(ctx, json.RawMessage(`{"command":"echo hi"}`))
	if err != nil {
		t.Fatalf("exit 0: %v", err)
	}
	if !strings.HasPrefix(out, "exit_code: 0\n") || !strings.Contains(out, "hi") {
		t.Fatalf("unexpected exit-0 output: %q", out)
	}

	out, err = def.Handler(ctx, json.RawMessage(`{"command":"echo boom >&2; exit 3"}`))
	if err != nil {
		t.Fatalf("non-zero exit must not return an error: %v", err)
	}
	if !strings.HasPrefix(out, "exit_code: 3\n") || !strings.Contains(out, "boom") {
		t.Fatalf("unexpected exit-3 output: %q", out)
	}

	timeoutCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := def.Handler(timeoutCtx, json.RawMessage(`{"command":"exec sleep 5"}`)); err == nil {
		t.Fatal("timeout must return an error")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v, want DeadlineExceeded", err)
	}

	if _, err := def.Handler(ctx, json.RawMessage(`{"command":"pwd","workdir":"../"}`)); err == nil {
		t.Fatal("workdir escape must be rejected")
	}
}

func TestExecTool_KillsSubprocessGroupAndCapsOutput(t *testing.T) {
	root := t.TempDir()
	def := NewExecTool(root)

	// 验证后台派生子进程继承 stdout/stderr 时，超时会强杀整个进程组而不会卡死阻塞
	start := time.Now()
	timeoutCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := def.Handler(timeoutCtx, json.RawMessage(`{"command":"sleep 30 & wait"}`))
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("subprocess group was not killed promptly on timeout (elapsed=%s)", elapsed)
	}

	// 验证 limitedBuffer 有界截断
	lb := &limitedBuffer{max: 16}
	_, _ = lb.Write([]byte("0123456789abcdef"))
	_, _ = lb.Write([]byte("EXTRA_BYTES"))
	got := lb.String()
	if !strings.HasPrefix(got, "0123456789abcdef") || !strings.Contains(got, "dropped 11 additional bytes") {
		t.Fatalf("unexpected limitedBuffer output: %q", got)
	}
}

func TestPersistentArtifactStore_ReopensAcrossRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "session.artifacts")
	store1, err := NewPersistentArtifactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	id1, err := store1.Save("exec", "line1\nline2\nline3\n")
	if err != nil {
		t.Fatal(err)
	}
	// Close 不应删除持久化目录
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// 模拟重启恢复
	store2, err := NewPersistentArtifactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	content, err := store2.ReadLines(id1, 1, 2)
	if err != nil {
		t.Fatalf("expected persisted artifact %q readable after reopen: %v", id1, err)
	}
	if !strings.Contains(content, "1: line1") || !strings.Contains(content, "2: line2") {
		t.Fatalf("unexpected reopened artifact content: %s", content)
	}
	id2, err := store2.Save("exec", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id2, "art_002_") {
		t.Fatalf("expected counter resumed past art_001, got %q", id2)
	}
}

func TestAttachments_AllowlistAndRichHandler(t *testing.T) {
	root := t.TempDir()
	pngData := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	writeTestFile(t, filepath.Join(root, "UPPER.PNG"), string(pngData))
	writeTestFile(t, filepath.Join(root, "README.md"), "# docs")

	// 大写扩展名 .PNG 应成功识别
	att, err := LoadAttachment(root, "UPPER.PNG")
	if err != nil {
		t.Fatalf("LoadAttachment(UPPER.PNG) failed: %v", err)
	}
	if att.Kind != "image" || att.MIMEType != "image/png" || len(att.Data) != len(pngData) {
		t.Fatalf("unexpected attachment: %+v", att)
	}

	// 普通文本/代码文件必须被拒绝（防止 TUI 单敲 README.md 被误拦截成附件）
	if _, err := LoadAttachment(root, "README.md"); err == nil {
		t.Fatalf("LoadAttachment must reject non-multimodal .md file")
	}

	// read_attachment 通过 RichHandler 返回精简元数据（不含 base64）+ Attachments
	def := NewReadAttachmentTool(root)
	if def.RichHandler == nil {
		t.Fatalf("read_attachment must use RichHandler")
	}
	meta, atts, err := def.RichHandler(context.Background(), json.RawMessage(`{"path":"UPPER.PNG"}`))
	if err != nil {
		t.Fatalf("read_attachment failed: %v", err)
	}
	if strings.Contains(meta, "data_base64") || !strings.Contains(meta, `"mime_type":"image/png"`) {
		t.Fatalf("expected compact metadata without base64, got: %s", meta)
	}
	if len(atts) != 1 || atts[0].MIMEType != "image/png" || len(atts[0].Data) != len(pngData) {
		t.Fatalf("unexpected RichHandler attachments: %+v", atts)
	}
}
