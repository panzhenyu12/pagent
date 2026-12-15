package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/tool"
)

func TestBridge_StdioDemoServerAndAllowlist(t *testing.T) {
	// 先编译本地 demo-mcp-server 到临时目录，测试真实 stdio 子进程握手与调用
	binPath := filepath.Join(t.TempDir(), "demo-mcp-server")
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/demo-mcp-server")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build demo-mcp-server failed: %v\n%s", err, string(out))
	}

	artifacts, err := tool.NewArtifactStore("")
	if err != nil {
		t.Fatal(err)
	}
	defer artifacts.Close()

	reg := tool.NewRegistry()
	ctx := context.Background()
	mgr, registered, err := BridgeServers(ctx, map[string]ServerConfig{
		"demo": {
			Command:      binPath,
			AllowedTools: []string{"calc_budget", "server_time"},
		},
	}, reg, artifacts, tool.DefaultOutputGuardConfig())
	if err != nil {
		t.Fatalf("BridgeServers stdio failed: %v", err)
	}
	defer mgr.Close()

	// 工具按字典序注册，保护 Prefix Cache
	if len(registered) != 2 || registered[0] != "mcp__demo__calc_budget" || registered[1] != "mcp__demo__server_time" {
		t.Fatalf("unexpected registered order: %+v", registered)
	}

	def, ok := reg.Get("mcp__demo__calc_budget")
	if !ok {
		t.Fatalf("mcp__demo__calc_budget not found in registry")
	}
	out, _, err := def.RichHandler(ctx, json.RawMessage(`{"uncached_input":1000,"cache_read":3000,"output":200}`))
	if err != nil {
		t.Fatalf("call calc_budget failed: %v", err)
	}
	// 1000*1 + 3000*0.2 + 200*4 = 1000 + 600 + 800 = 2400.0, hit = 75.0%
	if !strings.Contains(out, `"weighted_units":2400.0`) || !strings.Contains(out, `"cache_hit_pct":75.0`) {
		t.Fatalf("unexpected calc_budget output: %s", out)
	}
}

type handlerRoundTripper struct {
	handler http.Handler
}

func (h handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestBridge_StreamableHTTPAndErrorPropagation(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-http-1")
		if req.ID == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{"name": "echo", "description": "echo text", "inputSchema": map[string]any{"type": "object"}},
					{"name": "fail", "description": "always error", "inputSchema": map[string]any{"type": "object"}},
					{"name": "hidden", "description": "filtered out", "inputSchema": map[string]any{"type": "object"}},
				},
			}
		case "tools/call":
			m := req.Params.(map[string]any)
			if m["name"] == "fail" {
				result = map[string]any{
					"content": []map[string]any{{"type": "text", "text": "upstream failure"}},
					"isError": true,
				}
			} else {
				result = map[string]any{
					"content": []map[string]any{{"type": "text", "text": "hello from http mcp"}},
					"isError": false,
				}
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
	})

	reg := tool.NewRegistry()
	ctx := context.Background()
	mgr, registered, err := BridgeServers(ctx, map[string]ServerConfig{
		"remote": {
			URL:          "http://mcp.local/rpc",
			HTTPClient:   &http.Client{Transport: handlerRoundTripper{handler: handler}},
			AllowedTools: []string{"echo", "fail"}, // 过滤掉 hidden
		},
	}, reg, nil, tool.DefaultOutputGuardConfig())
	if err != nil {
		t.Fatalf("BridgeServers http failed: %v", err)
	}
	defer mgr.Close()

	if len(registered) != 2 || registered[0] != "mcp__remote__echo" || registered[1] != "mcp__remote__fail" {
		t.Fatalf("unexpected allowlisted tools: %+v", registered)
	}

	echoDef, _ := reg.Get("mcp__remote__echo")
	out, _, err := echoDef.RichHandler(ctx, json.RawMessage(`{}`))
	if err != nil || out != "hello from http mcp" {
		t.Fatalf("unexpected echo result: out=%q err=%v", out, err)
	}

	failDef, _ := reg.Get("mcp__remote__fail")
	if _, _, err := failDef.RichHandler(ctx, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "upstream failure") {
		t.Fatalf("expected isError propagated as Go error, got %v", err)
	}
}

func TestParseSSEResponse_HandlesLargePayloadOver64KB(t *testing.T) {
	bigText := strings.Repeat("x", 150*1024) // 150KB > 默认 bufio.Scanner 64KB 上限
	wire := `event: message` + "\n" + `data: {"jsonrpc":"2.0","id":7,"result":{"blob":"` + bigText + `"}}` + "\n\n"
	res, err := parseSSEResponse([]byte(wire), 7)
	if err != nil {
		t.Fatalf("parseSSEResponse failed on 150KB payload: %v", err)
	}
	if !strings.Contains(string(res), bigText[:64]) || len(res) < 150*1024 {
		t.Fatalf("unexpected decoded payload length: %d", len(res))
	}
}

// 回归：MCP 图片内容（如 chrome-devtools take_screenshot）解码为多模态附件，超限/损坏降级为文字说明。
func TestParseToolCallResult_ImagesBecomeAttachments(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nfake")
	raw := json.RawMessage(`{"content":[
		{"type":"text","text":"Took a screenshot"},
		{"type":"image","data":"` + base64.StdEncoding.EncodeToString(png) + `","mimeType":"image/png"},
		{"type":"image","data":"!!!not-base64","mimeType":"image/png"}
	]}`)
	text, atts, err := parseToolCallResult("take_screenshot", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(atts) != 1 || atts[0].MIMEType != "image/png" || atts[0].Kind != "image" || string(atts[0].Data) != string(png) {
		t.Fatalf("unexpected attachments: %+v", atts)
	}
	if !strings.Contains(text, "Took a screenshot") || !strings.Contains(text, "[image attached: image/png") || !strings.Contains(text, "invalid base64") {
		t.Fatalf("unexpected text: %s", text)
	}

	if _, _, err := parseToolCallResult("x", json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"boom"}]}`)); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected isError to surface, got %v", err)
	}
}
