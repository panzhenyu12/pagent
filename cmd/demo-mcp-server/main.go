package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// 一个极简的本地 stdio MCP Server 示例（纯标准库，约 110 行），
// 演示 MCP JSON-RPC 2.0 协议的 initialize / tools/list / tools/call 完整闭环。
// 暴露两个工具：
//   1. server_time：返回当前 UTC / 本地时间与主机名
//   2. calc_budget：根据 uncached_input / cache_read / output 估算加权预算单位与缓存命中率

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		// notifications 无 id，不回包
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		var resp rpcResp
		resp.JSONRPC = "2.0"
		resp.ID = req.ID

		switch req.Method {
		case "initialize":
			resp.Result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "pagent-demo-mcp", "version": "0.1.0"},
			}
		case "tools/list":
			resp.Result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "server_time",
						"description": "Return the current local and UTC RFC3339 timestamp from the demo MCP server.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
					{
						"name":        "calc_budget",
						"description": "Calculate pagent weighted token budget (uncached*1.0 + cache_read*0.2 + output*4.0) and cache hit ratio.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"uncached_input": map[string]any{"type": "integer", "description": "Uncached input tokens"},
								"cache_read":     map[string]any{"type": "integer", "description": "Cache read input tokens"},
								"output":         map[string]any{"type": "integer", "description": "Output tokens (including reasoning)"},
							},
							"required": []string{"uncached_input", "output"},
						},
					},
				},
			}
		case "tools/call":
			resp.Result = handleToolCall(req.Params)
		default:
			resp.Error = &rpcErr{Code: -32601, Message: "method not found: " + req.Method}
		}

		_ = enc.Encode(resp)
	}
}

func handleToolCall(rawParams json.RawMessage) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return toolTextResult("invalid params: "+err.Error(), true)
	}

	switch p.Name {
	case "server_time":
		now := time.Now()
		host, _ := os.Hostname()
		out := fmt.Sprintf(`{"local":%q,"utc":%q,"host":%q}`,
			now.Format(time.RFC3339), now.UTC().Format(time.RFC3339), host)
		return toolTextResult(out, false)
	case "calc_budget":
		var in struct {
			UncachedInput int `json:"uncached_input"`
			CacheRead     int `json:"cache_read"`
			Output        int `json:"output"`
		}
		if err := json.Unmarshal(p.Arguments, &in); err != nil {
			return toolTextResult("invalid calc_budget args: "+err.Error(), true)
		}
		totalIn := in.UncachedInput + in.CacheRead
		hitPct := 0.0
		if totalIn > 0 {
			hitPct = float64(in.CacheRead) / float64(totalIn) * 100
		}
		weighted := float64(in.UncachedInput)*1.0 + float64(in.CacheRead)*0.2 + float64(in.Output)*4.0
		out := fmt.Sprintf(`{"total_input":%d,"cache_hit_pct":%.1f,"weighted_units":%.1f}`, totalIn, hitPct, weighted)
		return toolTextResult(out, false)
	default:
		return toolTextResult("unknown tool: "+p.Name, true)
	}
}

func toolTextResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
}
