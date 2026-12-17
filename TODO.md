# pagent TODO & 学习路线备忘

> 记录已完成的核心模块（方便回看消化）与下一阶段待办实验。

---

## 已完成回顾（今日消化阅读清单）

- [x] **统一协议契约与模型热切换**：`internal/provider/provider.go`（Canonical History、`RoleTool` 打包、`ProviderMeta` 隔离、`NormalizedUsage` 加权记账）
- [x] **保序工具注册表与防爆窗治理**：`internal/tool/registry.go`、`output_guard.go`（双阈值 + UTF-8 Rune 截断 + `ArtifactStore`/`read_artifact`）、`path_guard.go`
- [x] **4 个极简本地工具**：`rg_search.go`、`read_file.go`、`write_file.go`、`exec_cmd.go`
- [x] **护栏与无锁并发执行器**：`internal/agent/guard.go`（`UseNumber()` SHA-256 指纹拦截自循环/乒乓循环 + 15% 预留预算软阈值）、`executor.go`（无锁并发 + 三重兜底 + `MergeResultsInOrder`）
- [x] **双层循环 + JSONL 持久化 + 安全压缩**：`internal/agent/loop.go`、`session.go`、`session_store.go`、`compact.go`（对齐 `RoleUser` 边界、无工具摘要）
- [x] **四大官方 SDK 适配层与原生流式/思考**：`openai_responses.go`（含 `previous_response_id` 自愈降级）、`openai_chat.go`、`anthropic.go`、`gemini.go`、`sse_middleware.go`（过滤 `: keep-alive`）
- [x] **Skill 渐进式披露 & MCP 桥接**：`internal/skill/skill.go`、`internal/mcp/{client,bridge}.go`、`cmd/demo-mcp-server`
- [x] **Bubble Tea 全屏交互式 TUI + 保留 `-p` 一次性命令**：`cmd/cli/{main,tui,ui}.go`

---

## 下一步待办（Next Up）

### ✅ P0：高危操作人工确认（HITL — Human-in-the-Loop）【已完成】

- [x] **工具权限分级**：在 `internal/tool` 中为 `ToolDef` 增加 `RiskLevel`（`RiskReadOnly` / `RiskSideEffect` / `RiskDangerous`，未标注默认 Fail-Closed 视为 `RiskSideEffect`），只读工具自动放行，`write_file`、`exec` 与 MCP 工具走审批门禁。
- [x] **可插拔审批钩子（Approval Gate）**：在 `internal/agent/approval.go` 实现 `Approver` 与 `ApprovalGate`（支持 `AllowOnce` / `AllowSession` / `Deny` + 拒绝理由回传），`exec` 按安全单命令前缀（如 `exec:go test`）细粒度放行且拦截 Shell 拼接/重定向/高危绕过；拒绝或取消均保证 `CallID` 强配对不触发 HTTP 400。
- [x] **并行调用串行审批队列**：单步并行高危调用按序串行确认（展示 `Approval 1/N`），审批通过项统一进入 `ExecuteParallel` 并发执行并按原序合流。
- [x] **Bubble Tea TUI 审批弹窗与 CLI 多模式策略**：在 `cmd/cli/tui.go` 实现内嵌审批卡片（支持 `[Y]/Enter` 允许一次、`[A]` 本会话放行、`[N]` 拒绝、`[R]` 附中文理由拒绝、`Esc` 取消本轮）与 `/approvals [clear]`；支持 4 档热切换审批模式（`ask` / `auto` / `yolo` / `readonly`，可通过 `-mode`、`/mode` 或 `Shift+Tab` 切换，顶栏实时展示徽章），其中 `auto` 由无工具独立 AI 安全审查官配合四协议原生 Structured JSON Output（`TurnRequest.JSONSchema`，含中转网关自动降级与硬红线兜底）完成自动判别与升级人工。
- [ ] **服务端强制参数绑定 & 间接 Prompt 注入隔离**（后续扩展）：梳理外部数据驱动工具调用时的边界测试。

### ✅ P1：TUI Markdown 富文本渲染（Glamour）+ 思考档位控制【已完成】

- [x] 引入 `github.com/charmbracelet/glamour`，流式输出期间保持零延迟原文增量，单轮完成（`tuiTurnDone`）后原地将本轮所有已完成 `blkAssistant` block 渲染为终端 Markdown（glamoured 标记防止二次渲染，渲染失败降级为原文）。
- [x] **思考档位控制（Thinking Budget）**：`TurnRequest.ThinkingLevel`（`off / auto / low / medium / high`）四家映射 — Anthropic `ThinkingConfigParamUnion{OfEnabled/OfDisabled}`（BudgetTokens 1024/8192/16000，自动抬高 MaxTokens）、OpenAI Responses `Reasoning.Effort`（low/medium/high）、Gemini `ThinkingConfig.ThinkingBudget`（-1/512/8192/24576）、OpenAI Chat 忽略；CLI `-thinking <level>` flag，TUI `/thinking [off|auto|low|medium|high]` 命令与会话级 getter/setter。

### ✅ P2：浏览器操作能力【方案 A 已完成，内置 CDP 暂缓】

- [x] **方案 A — 接入 Chrome DevTools MCP Server**：`mcp.chrome.json` 配置 `chrome-devtools-mcp`（`--isolated`，`allowed_tools` 精选 18 个核心工具），截图经 `CallToolRich` 解码为图片附件回传模型，浏览器工具全量走 HITL 审批门禁，stdio 子进程以进程组方式回收。
- ~~方案 B — 内置极简 Go Chrome 工具（chromedp / CDP）~~：暂缓，不做。

### 📊 P3：缓存统计、可观测性与自动化评测（Phase 3）

- [ ] **缓存统计与 Prefix Cache 诊断面板**：
  - 按 Step / 按 Turn / 按 Provider 统计 `CacheRead`、`CacheWrite`、`UncachedInput`、缓存命中率趋势与节省的预估费用（支持 `/usage` 展开分步缓存明细与 TUI 实时缓存曲线/状态条）。
  - 缓存失效告警：当连续两步同一 Provider 的 `CacheRead` 突降（如系统提示词漂移、工具顺序变化或历史被意外修改）时自动标红提示原因。
- [ ] 结构化 Trace 日志落盘（JSONL 记录每步完整 Prompt、ToolCalls、耗时、缓存命中率与错误码）。
- [ ] 在 `eval/` 下沉淀 30–50 条真实 Bad Case 黄金测试集，实现过程轨迹（Trajectory）+ 最终结果双层回归评测脚本。

### 🧠 P4：独立上下文 Sub-Agent 工具（Phase 4）

- [ ] 将复杂检索/代码审查封装为独立上下文的 `sub_agent` 工具，隔离大量中间检索噪音，仅把结构化结论回传给主会话。
- [ ] `/sessions` 命令：列出已有 JSONL 会话，支持交互选取续跑。

### 💾 P4.5：持久化改进（2026-12-15 评审新增）

- [x] **快照机制（snapshot event）**：`Compact()` 后追加 `snapshot` 事件，完整序列化当前 compacted history，下次启动直接从快照开始，回放成本从 O(全部历史) 降为 O(当前 history)。（b8d73ad；`LoadSessionEvents` 截断到最近快照，`loadAllSessionEvents` 保留全量审计入口）
- [x] **keepRecent 提升**：默认值 4 → 8，覆盖两个完整 turn，减少对 LLM summary 质量的依赖。（b8d73ad）
- [ ] **`/recompact` 命令**：summary 是单点失败；允许从 JSONL 原始事件重建完整历史后用更好的 prompt 重新摘要一次。
- [ ] **JSONL 轮转归档**：snapshot 写入后把旧事件归档到 `<session>.<n>.jsonl`，主文件只保留 snapshot 起的新数据，避免长期会话文件无限增长。

### 🧬 P5：Agent RSI — 双飞轮自我改进闭环（总纲见 `docs/RSI_BLUEPRINT.md`，详设见 `docs/RSI_DESIGN.md`，论文笔记见 `docs/RSI_NOTES.md`）

- [x] **M0 — 版本化 Harness 表面外置**：`harness/{system_prompt.md,config.json,embed.go}` 作为单一事实来源内嵌并支持 `-harness` / `PAGENT_HARNESS_DIR` / `~/.config/pagent/harness` 覆盖（禁 CWD 探测），`flag.Visit` 严格优先级、`DisallowUnknownFields` + 全字段校验、短 SHA-256 指纹。
- [x] **M1a — Trace 旁路 Schema + 并发评测与标定引擎**：旁路 `origin`/`origin_subtype` + `EventStep`/`EventTurn` + `TurnRequest.Temperature` + `ArtifactStore.SetKeepOnClose`；`internal/rsi/{task,grader,trace,runner,evaluate,calibrate}.go` 与 `cmd/rsi {smoke,eval,baseline,calibrate}`。
- [ ] **M1b — 真实 Trace 失败模式聚类与专项任务集**：聚类 Top 3 失败模式，编写 `eval/tasks`（6–8 题 × `k=3`）+ `eval/heldout`（5–6 题，含纯推理哨兵）+ 独立 fixtures，跑通 `baseline` 与 `calibrate`（基线通过率 25%–75%）。
- [ ] **M2 — L2 安全钩子内核 + Go AST 守卫 + `/learn`**：4 钩子契约 + `ToolRegistrar` + `read_skill`、外置不可写 `gatetests/`、`rsi lint`（`go/ast` 导入白名单/禁 `var`/`init`/`go`）、内核护栏 `min` 钳制、`/learn`（含三道防腐闸与脱敏抽象模式）及 Auto-Learn Delta 草案。
- [ ] **M3a / M3b — RRSI + GUARD + SIM 演化主循环**：纯函数引擎单测（退火预算/diff 重打标/小样本 $\delta$/`WeightedUnits`/Soft-HURT）+ LLM 驱动环路（三视角 Analyst/Digester、Proposer、双层 Critic + 有界修复、Worktree 编译冒烟与快进）。
- [ ] **M4 — SIM 跨模型重验 & 后训练数据工厂**：`cmd/rsi revalidate`（换模型/新权重消融剪枝）+ `cmd/rsi export --format sft|dpo`（7B/8B Colab L4 预演 → 未来 Qwen4-35B 定向 LoRA + RLVR）。
