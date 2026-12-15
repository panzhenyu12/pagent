# pagent — Go 轻量级 AI Agent（MD + rg + Skills + MCP）

从零用 Go 实现的**「薄控制流、厚执行环境（Thin Loop + Thick Harness）」**生产级 AI Agent 底座，完整接入 OpenAI Responses API、OpenAI Chat Completions、Anthropic Claude Messages、Google Gemini 四大官方 SDK，支持**会话中途热切换模型**、**Append-Only JSONL 断点续跑**、**安全上下文压缩**、**Skill 渐进式披露**与**MCP（stdio / Streamable HTTP）客户端桥接**。

---

## 核心特性

- **双层循环架构**：`Session`（外层多轮会话 + JSONL 持久化 + `ArtifactStore`）+ `RunTurn`（内层自主循环 + 无工具熔断收尾 `finishWithoutTools`）。
- **四大协议统一适配与中途热切换**：
  - `openai_responses`（`openai-go/responses`）：同模型自动 `previous_response_id` 增量续接；切换模型、触发压缩或修改 SystemPrompt 时自动回退无状态全量重放。
  - `openai_chat`（`openai-go`）：支持 DeepSeek / OpenAI / Ollama / 任意兼容网关。
  - `anthropic`（`anthropic-sdk-go`）：顶层 `system`、相邻同角色自动合并、跨模型 `tool_use.id` 字符集清洗、原生 `is_error`、`InputTokens + CacheRead + CacheWrite` 独立记账。
  - `gemini`（`google.golang.org/genai`）：同厂商 `ThoughtSignature` 透传、异构省略、过滤 `Thought=true` 内部思考、`Candidates + Thoughts` 输出账单合并。
- **确定性后端护栏（Thick Harness）**：
  - **保序 `ToolRegistry`**：显式 `order []string` 维护工具声明顺序，保护 LLM Prefix Cache。
  - **`LoopGuard`**：步数上限、加权 Token 预算软阈值（预留 15% 给无工具收尾）、SHA-256 规范化指纹（`json.Decoder.UseNumber()` 保 64 位大整数精度）拦截原地死循环与 A-B-A-B 乒乓循环。
  - **`ExecuteParallel`**：无锁预分配并发、工具存在性检查、`json.Valid` 校验、独立超时与 `defer recover()` 防 panic，严守 N-for-N `CallID` 强配对铁律。
  - **`OutputGuard` + `ArtifactStore`**：行数 + 字节数双阈值判定、UTF-8 Rune 边界安全头尾截断、不透明 `artifact_id` 落盘与 `read_artifact` 按行精读。
  - **JSONL 持久化 + 安全压缩**：崩溃安全追加写，`findSafeSplitIndex` 严格对齐 `RoleUser` 边界绝不劈开工具配对。
- **Skill 渐进式披露（`internal/skill`）**：启动期仅扫 `skills/*/SKILL.md` 的 YAML frontmatter 元数据并按名称排序拼入 SystemPrompt；命中任务时由模型按需用 `read_file` 读取完整 SOP，零额外工具。
- **MCP 协议桥接（`internal/mcp`）**：纯标准库 JSON-RPC 2.0 客户端，支持 `stdio` 子进程与 `Streamable HTTP`（含 SSE 响应与 `Mcp-Session-Id`），按 Server/Tool 排好序注册进 `ToolRegistry`（自动享受 `OutputGuard`、`ExecuteParallel`、`LoopGuard` 与 `allowed_tools` 白名单），自带 `cmd/demo-mcp-server` 开箱即测。

---

## 快速开始

### 1. 配置环境变量
```bash
cp .env.example .env
# 编辑 .env 填入你的 API Key / BaseURL / Model（.env 已在 .gitignore 中排除）
```

### 2. 编译与单测
```bash
go test -race ./...
go build -o ./bin/pagent ./cmd/cli
go build -o ./bin/demo-mcp-server ./cmd/demo-mcp-server
```

### 3. 启动交互式 Bubble Tea TUI（接入 OpenAI Responses + Skills + MCP）
```bash
# 交互终端默认启动全屏 Bubble Tea TUI（支持流式思考/正文、工具卡片、鼠标/PgUp/PgDn 滚屏、Ctrl+T 折叠思考、Esc 中断单轮）
./bin/pagent \
  -provider responses \
  -root . \
  -skills skills \
  -mcp mcp.example.json \
  -session .artifacts/demo.jsonl

# 如需关闭全屏 TUI 回退到行式终端 REPL，可加 -tui=false
```

### 4. 单次非交互实测示例（完整保留 `-p` 一次性命令）
```bash
./bin/pagent -provider responses -root . -skills skills -mcp mcp.example.json \
  -p "请按 kb-audit 技能审计知识库文档，并调用 demo MCP 工具计算 uncached=2000, cache_read=6000, output=500 的加权预算"
```

### 5. 联网搜索与浏览器
- **原生联网搜索（默认开启，无需额外 API Key）**：在 OpenAI Responses（`web_search`）与 Anthropic（`web_search_20250305`）上直接声明厂商服务端搜索工具，由模型自主决定是否搜索，结果以 `Sources:` 引用列表追加在回答末尾。Chat Completions（如 deepseek）与 Gemini 不支持，会静默忽略。用 `-web-search=false` 或 `/search off` 关闭。
- **Chrome 浏览器（MCP）**：`mcp.chrome.json` 通过 `npx chrome-devtools-mcp` 启动独立配置的 Chrome（`--isolated`），并用 `allowed_tools` 精选 18 个核心工具（打开页面 / 快照 / 截图 / 点击 / 填表 / 执行脚本 / 网络与控制台）。截图会作为图片附件回传给模型；所有浏览器工具都走审批门禁。
```bash
./bin/pagent -provider claude -mcp mcp.chrome.json
```

### 6. CLI 内置命令
- `/model <spec>`：会话中途热切换模型，例如 `/model responses`、`/model chat`、`/model claude`、`/model gemini`
- `/search [on|off]`：查看或切换原生联网搜索
- `/skills`：查看已发现的渐进式披露 Skill 列表
- `/tools`：查看按 Prefix Cache 顺序注册的全部本地 + MCP 工具
- `/usage`：查看会话累计 Token、缓存命中率与加权预算
- `/history`：查看规范消息流与每条消息附带的 `ProviderMeta`
- `/compact`：手动将前段历史折叠为结构化摘要（并写入 JSONL）
- `/reset`：清空内存对话历史
- `/exit`：退出并清理子进程与临时 Artifact 目录

---

## 目录结构

```text
pagent/
├── cmd/
│   ├── cli/main.go                  # 交互式 REPL 与单次执行入口
│   └── demo-mcp-server/main.go      # 极简本地 stdio MCP Server 示例（server_time / calc_budget）
├── internal/
│   ├── provider/                    # 统一契约 + 4 大官方 SDK 适配层 + 工厂
│   ├── tool/                        # 保序 Registry + OutputGuard/ArtifactStore + 4 本地工具
│   ├── skill/                       # SKILL.md 渐进式披露扫描与索引构建
│   ├── mcp/                         # MCP stdio / Streamable HTTP 客户端与 ToolRegistry 桥接
│   └── agent/                       # LoopGuard + ExecuteParallel + Session + RunTurn + JSONL + Compaction
├── skills/                          # 示例 Skills（kb-audit / go-review）
├── docs/                            # 架构蓝图与示例 Markdown 知识库（docs/kb/）
├── mcp.example.json                 # MCP 配置文件示例
├── mcp.chrome.json                  # Chrome DevTools MCP 配置（精选浏览器工具白名单）
└── .env.example
```
