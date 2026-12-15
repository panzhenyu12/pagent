package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// maxMCPImageBytes 限制单张 MCP 图片（如浏览器截图）回传给模型的最大字节数，超出则只保留文字说明。
const maxMCPImageBytes = 5 << 20

const protocolVersion = "2024-11-05"

// ServerConfig 描述单个 MCP Server 的连接方式（与 Claude/Cursor 标准 mcp.json 格式一致）。
// 支持两种标准传输：
//   - stdio：配置 Command (+ Args / Env)
//   - Streamable HTTP：配置 URL (+ Headers)
type ServerConfig struct {
	Command      string            `json:"command,omitempty"`
	Args         []string          `json:"args,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	URL          string            `json:"url,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	AllowedTools []string          `json:"allowed_tools,omitempty"` // 可选白名单，防止多 Server 工具爆炸
	HTTPClient   *http.Client      `json:"-"`                       // 可选自定义 HTTP 客户端（便于超时/TLS 定制与离线单测）
}

// ConfigFile 对应 mcp.json 顶层结构。
type ConfigFile struct {
	MCPServers map[string]ServerConfig `json:"mcpServers"`
}

// ToolInfo 表示 MCP Server 通过 tools/list 暴露的工具元数据。
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type readResult struct {
	msg json.RawMessage
	err error
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Client 是一个极简、零外部依赖的 MCP JSON-RPC 2.0 客户端，支持 stdio 子进程与 Streamable HTTP。
type Client struct {
	name   string
	cfg    ServerConfig
	nextID atomic.Int64

	// stdio transport state
	mu        sync.Mutex
	pendingMu sync.Mutex
	pending   map[int64]chan readResult
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	scanner   *bufio.Scanner

	// HTTP transport state
	httpClient *http.Client
	sessionID  string
}

// Dial 建立到指定 MCP Server 的连接并完成标准 initialize -> notifications/initialized 握手。
func Dial(ctx context.Context, name string, cfg ServerConfig) (*Client, error) {
	c := &Client{
		name: name,
		cfg:  cfg,
	}

	switch {
	case strings.TrimSpace(cfg.Command) != "":
		if err := c.startStdio(cfg); err != nil {
			return nil, fmt.Errorf("mcp %q start stdio: %w", name, err)
		}
	case strings.TrimSpace(cfg.URL) != "":
		if cfg.HTTPClient != nil {
			c.httpClient = cfg.HTTPClient
		} else {
			c.httpClient = &http.Client{}
		}
	default:
		return nil, fmt.Errorf("mcp %q: either command (stdio) or url (http) must be set", name)
	}

	initParams := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "pagent",
			"version": "0.2.0",
		},
	}
	if _, err := c.call(ctx, "initialize", initParams); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %q initialize failed: %w", name, err)
	}
	if err := c.notify(ctx, "notifications/initialized", map[string]any{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %q initialized notification failed: %w", name, err)
	}
	return c, nil
}

func (c *Client) startStdio(cfg ServerConfig) error {
	// 不把单次 Dial 的 ctx 绑定到子进程生命周期，由 Close() 显式回收子进程
	cmd := exec.Command(cfg.Command, cfg.Args...)
	// 独立进程组：npx/sh 包装的 Server 会再拉起 node、Chrome 等孙进程，Close 时需整组回收，防止残留浏览器进程
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), flattenEnv(cfg.Env)...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	// 子进程 stderr 丢弃或留给调试，避免污染 CLI 主输出
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return err
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)

	c.cmd = cmd
	c.stdin = stdin
	c.scanner = sc
	c.pending = make(map[int64]chan readResult)
	go c.readStdio()
	return nil
}

// ListTools 调用 tools/list 拉取工具清单（支持 nextCursor 分页）并按 Name 稳定排序。
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	var all []ToolInfo
	cursor := ""
	for {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		raw, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return nil, fmt.Errorf("mcp %q tools/list: %w", c.name, err)
		}
		var resp struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("mcp %q decode tools/list: %w", c.name, err)
		}
		for _, t := range resp.Tools {
			if len(t.InputSchema) == 0 || !json.Valid(t.InputSchema) {
				t.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			all = append(all, t)
		}
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].Name < all[j].Name
	})
	return all, nil
}

// CallTool 调用远端或子进程 MCP 工具，将返回的 content[] 展平为文本结果（丢弃图片等二进制内容）。
func (c *Client) CallTool(ctx context.Context, toolName string, rawArgs json.RawMessage) (string, error) {
	text, _, err := c.CallToolRich(ctx, toolName, rawArgs)
	return text, err
}

// CallToolRich 调用 MCP 工具并同时返回文本与图片内容（如 chrome-devtools 的 take_screenshot），
// 图片以多模态附件形式回传给模型。
func (c *Client) CallToolRich(ctx context.Context, toolName string, rawArgs json.RawMessage) (string, []provider.Attachment, error) {
	argsObj := map[string]any{}
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &argsObj); err != nil {
			return "", nil, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}

	raw, err := c.call(ctx, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": argsObj,
	})
	if err != nil {
		return "", nil, err
	}
	return parseToolCallResult(toolName, raw)
}

// parseToolCallResult 解析 tools/call 的 content[]：text 拼接为正文，image 解码为附件（超限或损坏则降级为文字说明）。
func parseToolCallResult(toolName string, raw json.RawMessage) (string, []provider.Attachment, error) {
	var resp struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MIMEType string `json:"mimeType"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return string(raw), nil, nil
	}

	var parts []string
	var atts []provider.Attachment
	for _, item := range resp.Content {
		switch {
		case item.Type == "image" && item.Data != "":
			data, decErr := base64.StdEncoding.DecodeString(item.Data)
			switch {
			case decErr != nil:
				parts = append(parts, "[image omitted: invalid base64]")
			case len(data) > maxMCPImageBytes:
				parts = append(parts, fmt.Sprintf("[image omitted: %d bytes exceeds %d byte limit]", len(data), maxMCPImageBytes))
			default:
				mime := item.MIMEType
				if mime == "" {
					mime = "image/png"
				}
				atts = append(atts, provider.Attachment{
					Kind:     "image",
					MIMEType: mime,
					Filename: fmt.Sprintf("%s_%d.%s", toolName, len(atts)+1, strings.TrimPrefix(mime, "image/")),
					Data:     data,
				})
				parts = append(parts, fmt.Sprintf("[image attached: %s, %d bytes]", mime, len(data)))
			}
		case item.Text != "":
			parts = append(parts, item.Text)
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" {
		text = string(raw)
	}
	if resp.IsError {
		return "", nil, fmt.Errorf("mcp tool %q returned error: %s", toolName, text)
	}
	return text, atts, nil
}

// Close 关闭底层传输与子进程。
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stdin != nil {
		_ = c.stdin.Close()
		c.stdin = nil
	}
	if c.cmd != nil {
		if c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
			_ = c.cmd.Process.Kill()
		}
		_ = c.cmd.Wait()
		c.cmd = nil
	}
	return nil
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	if c.httpClient != nil {
		return c.callHTTP(ctx, req)
	}
	return c.callStdio(ctx, req)
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	req := rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	if c.httpClient != nil {
		_, err := c.callHTTP(ctx, req)
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stdin == nil {
		return fmt.Errorf("stdio client closed")
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = c.stdin.Write(append(b, '\n'))
	return err
}

func (c *Client) readStdio() {
	for c.scanner.Scan() {
		line := strings.TrimSpace(c.scanner.Text())
		if line == "" {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			continue // 忽略子进程打印的非 JSON-RPC 日志行
		}
		if resp.ID == nil {
			continue // 忽略服务端主动推送的通知
		}
		c.pendingMu.Lock()
		ch := c.pending[*resp.ID]
		if ch != nil {
			delete(c.pending, *resp.ID)
		}
		c.pendingMu.Unlock()
		if ch == nil {
			continue
		}
		if resp.Error != nil {
			ch <- readResult{err: fmt.Errorf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)}
		} else {
			ch <- readResult{msg: resp.Result}
		}
	}
	if err := c.scanner.Err(); err != nil {
		c.failPending(err)
	} else {
		c.failPending(io.EOF)
	}
}

func (c *Client) failPending(err error) {
	c.pendingMu.Lock()
	pending := c.pending
	c.pending = make(map[int64]chan readResult)
	c.pendingMu.Unlock()
	for _, ch := range pending {
		ch <- readResult{err: err}
	}
}

func (c *Client) callStdio(ctx context.Context, req rpcRequest) (json.RawMessage, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ch := make(chan readResult, 1)
	c.pendingMu.Lock()
	if c.pending == nil {
		c.pendingMu.Unlock()
		return nil, fmt.Errorf("stdio client closed")
	}
	c.pending[req.ID] = ch
	c.pendingMu.Unlock()

	c.mu.Lock()
	if c.stdin == nil {
		c.mu.Unlock()
		c.removePending(req.ID)
		return nil, fmt.Errorf("stdio client closed")
	}
	_, err = c.stdin.Write(append(payload, '\n'))
	c.mu.Unlock()
	if err != nil {
		c.removePending(req.ID)
		return nil, fmt.Errorf("write request: %w", err)
	}

	select {
	case <-ctx.Done():
		c.removePending(req.ID)
		return nil, ctx.Err()
	case r := <-ch:
		return r.msg, r.err
	}
}

func (c *Client) removePending(id int64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

func (c *Client) callHTTP(ctx context.Context, req rpcRequest) (json.RawMessage, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.cfg.Headers {
		httpReq.Header.Set(k, v)
	}
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid != "" {
		httpReq.Header.Set("Mcp-Session-Id", sid)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if newSID := resp.Header.Get("Mcp-Session-Id"); newSID != "" {
		c.mu.Lock()
		c.sessionID = newSID
		c.mu.Unlock()
	}

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))
	}
	if req.ID == 0 {
		return nil, nil // notification
	}

	// 兼容 Streamable HTTP 直接返回 application/json 或 text/event-stream (SSE)
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		return parseSSEResponse(rawBody, req.ID)
	}
	var rpcResp rpcResponse
	if err := json.Unmarshal(rawBody, &rpcResp); err != nil {
		return nil, fmt.Errorf("decode rpc json: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("rpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func parseSSEResponse(raw []byte, targetID int64) (json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	// 放宽单行 SSE data 上限到 4MB，兼容大 DOM 快照/大 JSON 工具返回（避免默认 64KB ErrTooLong）
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var rpcResp rpcResponse
		if err := json.Unmarshal([]byte(data), &rpcResp); err != nil {
			continue
		}
		if rpcResp.ID != nil && *rpcResp.ID == targetID {
			if rpcResp.Error != nil {
				return nil, fmt.Errorf("rpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
			}
			return rpcResp.Result, nil
		}
	}
	return nil, fmt.Errorf("no matching JSON-RPC response id=%d in SSE stream", targetID)
}

func flattenEnv(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(m))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}
