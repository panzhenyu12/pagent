package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Manager 统一管理已连接的 MCP Client 生命周期，供 CLI 退出时优雅关闭所有子进程。
type Manager struct {
	clients []*Client
}

// Close 关闭全部已连接的 MCP 客户端。
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	var firstErr error
	for _, c := range m.clients {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	m.clients = nil
	return firstErr
}

// LoadConfig 从 mcp.json 文件解析 MCP Server 配置。
func LoadConfig(path string) (ConfigFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ConfigFile{}, fmt.Errorf("read mcp config %q: %w", path, err)
	}
	var cfg ConfigFile
	if err := json.Unmarshal(data, &cfg); err != nil {
		return ConfigFile{}, fmt.Errorf("parse mcp config %q: %w", path, err)
	}
	return cfg, nil
}

// LoadAndBridge 读取 mcp.json，按 server 名称排序后依次握手、拉取 tools/list，
// 并自动套上 OutputGuard 桥接注册到 tool.Registry（保持确定性注册顺序，保护 Prefix Cache）。
func LoadAndBridge(
	ctx context.Context,
	configPath string,
	reg *tool.Registry,
	artifacts *tool.ArtifactStore,
	guardCfg tool.OutputGuardConfig,
) (*Manager, []string, error) {
	cfgFile, err := LoadConfig(configPath)
	if err != nil {
		return nil, nil, err
	}
	return BridgeServers(ctx, cfgFile.MCPServers, reg, artifacts, guardCfg)
}

// BridgeServers 连接一组 MCP Server 并将其暴露的工具桥接到 tool.Registry。
// 返回 Manager（用于关闭）以及注册成功的工具名列表。
func BridgeServers(
	ctx context.Context,
	servers map[string]ServerConfig,
	reg *tool.Registry,
	artifacts *tool.ArtifactStore,
	guardCfg tool.OutputGuardConfig,
) (*Manager, []string, error) {
	mgr := &Manager{}
	if len(servers) == 0 {
		return mgr, nil, nil
	}

	// 严格按 Server 名称排序，杜绝 Go map 无序遍历破坏 Prefix Cache
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	var registered []string
	for _, serverName := range names {
		srvCfg := servers[serverName]
		client, err := Dial(ctx, serverName, srvCfg)
		if err != nil {
			_ = mgr.Close()
			return nil, nil, err
		}
		mgr.clients = append(mgr.clients, client)

		tools, err := client.ListTools(ctx)
		if err != nil {
			_ = mgr.Close()
			return nil, nil, err
		}

		allowSet := toAllowSet(srvCfg.AllowedTools)
		for _, mt := range tools {
			if len(allowSet) > 0 {
				if _, ok := allowSet[mt.Name]; !ok {
					continue
				}
			}

			// 命名空间 + 字符集清洗，确保 OpenAI / Anthropic / Gemini 全部合法
			fullName := fmt.Sprintf("mcp__%s__%s", sanitizeToolSegment(serverName), sanitizeToolSegment(mt.Name))
			desc := mt.Description
			if desc == "" {
				desc = fmt.Sprintf("MCP tool %s from server %s", mt.Name, serverName)
			} else {
				desc = fmt.Sprintf("[MCP:%s] %s", serverName, desc)
			}

			mcpClient := client
			remoteToolName := mt.Name
			def := tool.ToolDef{
				Name:        fullName,
				Description: desc,
				InputSchema: mt.InputSchema,
				RiskLevel:   tool.RiskSideEffect,
				RichHandler: func(callCtx context.Context, args json.RawMessage) (string, []provider.Attachment, error) {
					return mcpClient.CallToolRich(callCtx, remoteToolName, args)
				},
			}
			if err := reg.RegisterWithGuard(def, artifacts, guardCfg); err != nil {
				_ = mgr.Close()
				return nil, nil, fmt.Errorf("register mcp tool %q: %w", fullName, err)
			}
			registered = append(registered, fullName)
		}
	}

	return mgr, registered, nil
}

func toAllowSet(list []string) map[string]struct{} {
	if len(list) == 0 {
		return nil
	}
	m := make(map[string]struct{}, len(list))
	for _, item := range list {
		if s := strings.TrimSpace(item); s != "" {
			m[s] = struct{}{}
		}
	}
	return m
}

func sanitizeToolSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "tool"
	}
	return out
}
