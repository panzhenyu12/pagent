# pagent — Go 轻量级 AI Agent（MD + rg）架构蓝图与开发指南

> 项目目标：使用 Go 语言从零构建一套**「零重型编排框架、薄控制流、厚执行环境（Harness）」**的生产级 AI Agent 底座，同时作为深入学习多模型协议适配、上下文治理与 Agent 工程护栏的实践项目。

---

## 1. 核心架构理念（反过度设计）

1. **薄控制流，厚执行环境（Thin Loop + Thick Harness）**
   - 不做重型 DAG 编排：主循环退化为极简的 `for` loop，把任务规划、路径调整和何时结束（`stop_reason`）交给大模型。
   - 把确定性底线写死在后端：并发容错、死循环拦截、Token 预算熔断、超长输出治理、权限隔离与状态持久化全部做成可插拔中间件（Harness）。
2. **千级文档坚持 `MD + rg`，不上重型向量 RAG**
   - 保留 Markdown 完整章节结构与上下文前提，零异步切片与向量同步成本。
   - 通过 `INDEX.md` 目录导航 + `ripgrep` 检索 + 按行号精读，配合工具层防爆窗截断，实现高精度检索。
3. **清晰的分层复用边界**
   - 协议与传输层（复用官方 SDK）：`openai-go`、`anthropic-sdk-go`、`google.golang.org/genai`。
   - 调度循环、规范消息转换与护栏层（自主掌控）：透明、零黑盒、易单测、易排障。

---

## 2. 系统分层与模块依赖（严格无环 DAG）

```text
cmd/cli (交互 REPL / /model 热切换)
   │
   ▼
internal/agent (Session + RunTurn + LoopGuard + ExecuteParallel)
   ├──► internal/tool (ToolRegistry + OutputGuard + ArtifactStore + rg_search + read_file)
   └──► internal/provider (Canonical Contract + 4 大协议 Adapter)
           ├── openai_chat.go       (OpenAI 兼容 Chat Completions：DeepSeek / OpenAI / Ollama)
           ├── openai_responses.go  (OpenAI Responses API：支持 previous_response_id + 自动回退)
           ├── anthropic.go         (Claude Messages API：tool_use / tool_result / is_error)
           └── gemini.go            (Gemini generateContent：thoughtSignature / FunctionResponse)
```

---

## 3. 多模型协议归一化与会话中途切换设计

### 3.1 单一真相源（Canonical History）
- `Session` 只保存一套厂商无关的规范消息序列 `[]provider.Message`（角色仅含 `user` / `assistant` / `tool`；`SystemPrompt` 独立放在 `TurnRequest` 顶层）。
- 一次并行工具调用的 N 个返回结果统一打包进一条 `Message{Role: RoleTool, ToolResults: [...]}`，每条 `ToolResult` 同时保留 `CallID`、`ToolName`、`Content`、`IsError`：
  - OpenAI Chat / Responses 使用 `CallID` 展开为 N 条回包；
  - Anthropic Claude 合并为 1 条 `user` 消息内的 N 个 `tool_result` block（天然满足严格 user/assistant 交替约束）；
  - Google Gemini 合并为 1 条 `user` Content 内的 N 个 `FunctionResponse` part（使用 `ToolName` 配对）。

### 3.2 会话中途切换模型（Provider Switching）
- 厂商私有状态（如 OpenAI Responses 的 `ResponseID`、Gemini 的 `ThoughtSignature`）作为可选字段附着在 `Message.ProviderMeta` / `ToolCall.ThoughtSignature` 上。
- **同厂商连续对话**：Adapter 可读取自身的私有字段享受原生优化（例如 Responses API 自动续接 `previous_response_id` 节省重传，Gemini 原样回传 `thoughtSignature` 保持推理连贯）。
- **跨模型/跨协议切换**（如第 1 轮用 Claude，第 2 轮 `/model gemini:...` 或 `/model responses:...`）：新 Adapter 检测到 `ProviderMeta` 与自身不匹配（或系统提示词/历史发生变化）时，自动忽略异构私有字段并基于完整 Canonical History 做无状态全量重放。

### 3.3 Token 记账归一化（`NormalizedUsage`）
| Provider | 原始字段陷阱 | 归一化映射规则 |
|---|---|---|
| OpenAI Chat / Responses | `input_tokens` 已含 `cached_tokens`；`output_tokens` 已含 `reasoning_tokens` | `UncachedInput = input - cached`；`CacheRead = cached`；`Output = output`；`Reasoning = reasoning` |
| Anthropic Claude | `input_tokens` **不含**缓存读写 Token | `UncachedInput = input_tokens`；`CacheRead = cache_read_input_tokens`；`CacheWrite = cache_creation_input_tokens`；`Output = output_tokens` |
| Google Gemini | `promptTokenCount` 已含缓存；`candidatesTokenCount` **不含** `thoughtsTokenCount` | `UncachedInput = prompt - cached`；`CacheRead = cached`；`Output = candidates + thoughts`；`Reasoning = thoughts` |

---

## 4. Phase 1 步步推进里程碑

1. **Step 1**：初始化独立仓库与统一协议契约（`internal/provider/provider.go`）
2. **Step 2**：保序 `ToolRegistry`、`OutputGuard` + `ArtifactStore`、`rg_search`、`read_file`
3. **Step 3**：`LoopGuard`（加权预算 + SHA-256 指纹去重）与 `ExecuteParallel`（无锁并发 + 三重兜底）
4. **Step 4**：`Session` + `RunTurn` 双层循环与无工具收尾（`MockProvider` 端到端单测）
5. **Step 5**：四大协议 Provider 适配层（`chat` / `responses` / `claude` / `gemini`）与跨模型切换测试
6. **Step 6**：CLI 多轮交互（支持 `/model` 热切换、`/usage`）与实弹联调
