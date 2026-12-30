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

## 当前阶段

暂停新增功能。优先检查长任务的中断恢复、复盘成本、证据完整性和版本一致性。工程完成情况与长期效果验收分别记录。

- [x] 单轮压缩、窗口配置、恢复输入水位、异常摘要回退与中间证据复盘。
- [x] 后台复盘请求上限、整册整理改为默认手动、同册合并后的建议重新复核。
- [x] 简化 `/learn` 帮助、隔离旧评测参数、收拢 `rsi exp` 及统一安装入口。
- [ ] 继续观察实际任务中的误判、重复指导、方法迁移和复盘增量成本。记录对照与失败，不用单次命中率代替任务效果。

## 下一步待办（Next Up）

### ✅ P0：高危操作人工确认（HITL — Human-in-the-Loop）【已完成】

- [x] **工具权限分级**：在 `internal/tool` 中为 `ToolDef` 增加 `RiskLevel`（`RiskReadOnly` / `RiskSideEffect` / `RiskDangerous`，未标注默认 Fail-Closed 视为 `RiskSideEffect`），只读工具自动放行，`write_file`、`exec` 与 MCP 工具走审批门禁。
- [x] **可插拔审批钩子（Approval Gate）**：在 `internal/agent/approval.go` 实现 `Approver` 与 `ApprovalGate`（支持 `AllowOnce` / `AllowSession` / `Deny` + 拒绝理由回传），`exec` 按安全单命令前缀（如 `exec:go test`）细粒度放行且拦截 Shell 拼接/重定向/高危绕过；拒绝或取消均保证 `CallID` 强配对不触发 HTTP 400。
- [x] **并行调用串行审批队列**：单步并行高危调用按序串行确认（展示 `Approval 1/N`），审批通过项统一进入 `ExecuteParallel` 并发执行并按原序合流。
- [x] **Bubble Tea TUI 审批弹窗与 CLI 多模式策略**：在 `cmd/cli/tui.go` 实现内嵌审批卡片（支持 `[Y]/Enter` 允许一次、`[A]` 本会话放行、`[N]` 拒绝、`[R]` 附中文理由拒绝、`Esc` 取消本轮）与 `/approvals [clear]`；支持 4 档热切换审批模式（`ask` / `auto` / `yolo` / `readonly`，可通过 `-mode`、`/mode` 或 `Shift+Tab` 切换，顶栏实时展示徽章），其中 `auto` 由无工具独立 AI 安全审查官配合四协议原生 Structured JSON Output（`TurnRequest.JSONSchema`，含中转网关自动降级与硬红线兜底）完成自动判别与升级人工。
- [ ] **服务端强制参数绑定 & 间接 Prompt 注入隔离**（后续扩展）：梳理外部数据驱动工具调用时的边界测试。

### ✅ P1：TUI Markdown 富文本渲染（Glamour）+ 思考档位控制【已完成】

- [x] 引入 `github.com/charmbracelet/glamour`，流式输出期间保持零延迟原文增量，单轮完成（`tuiTurnDone`）后原地将本轮所有已完成 `blkAssistant` block 渲染为终端 Markdown（glamoured 标记防止二次渲染，渲染失败降级为原文）。
- [x] **思考档位控制（Thinking Budget）**：`TurnRequest.ThinkingLevel`（`off / auto / low / medium / high`）四家映射 — Anthropic `ThinkingConfigParamUnion{OfEnabled/OfDisabled}`（BudgetTokens 1024/8192/16000，自动抬高 MaxTokens）、OpenAI Responses `Reasoning.Effort`（low/medium/high）、Gemini `ThinkingConfig.ThinkingBudget`（-1/512/8192/24576）、OpenAI Chat 的 deepseek-flash 支持 thinking / reasoning_effort 和工具历史回传；CLI `-thinking <level>` flag，TUI `/thinking [off|auto|low|medium|high]` 命令与会话级 getter/setter。

### ✅ P2：浏览器操作能力【方案 A 已完成，内置 CDP 暂缓】

- [x] **方案 A — 接入 Chrome DevTools MCP Server**：`mcp.chrome.json` 配置 `chrome-devtools-mcp`（`--isolated`，`allowed_tools` 精选 18 个核心工具），截图经 `CallToolRich` 解码为图片附件回传模型，浏览器工具全量走 HITL 审批门禁，stdio 子进程以进程组方式回收。
- ~~方案 B — 内置极简 Go Chrome 工具（chromedp / CDP）~~：暂缓，不做。

### 📊 P3：缓存统计、可观测性与自动化评测（Phase 3）

- [ ] **缓存统计与 Prefix Cache 诊断面板**：
  - [x] TUI 状态栏区分最近一步、本轮、会话累计命中率，`/usage` 展开分步账单，恢复会话后保留统计。
  - [ ] 按 Provider 统计命中率趋势与预估节省费用。
  - 缓存失效告警：当连续两步同一 Provider 的 `CacheRead` 突降（如系统提示词漂移、工具顺序变化或历史被意外修改）时自动标红提示原因。
- [ ] 结构化 Trace 日志落盘（JSONL 记录每步完整 Prompt、ToolCalls、耗时、缓存命中率与错误码）。
- [ ] 在 `eval/` 下沉淀 30–50 条真实 Bad Case 黄金测试集，实现过程轨迹（Trajectory）+ 最终结果双层回归评测脚本。

### 🧠 P4：独立上下文 Sub-Agent 工具（Phase 4）

- [ ] 将复杂检索/代码审查封装为独立上下文的 `sub_agent` 工具，隔离大量中间检索噪音，仅把结构化结论回传给主会话。
- [x] `/sessions` 命令：按工作区列出自动保存的 JSONL 会话，支持编号或 ID 续跑。

### 💾 P4.5：持久化改进（2026-12-15 评审新增）

- [x] **快照机制（snapshot event）**：`Compact()` 后追加 `snapshot` 事件，完整序列化当前 compacted history，下次启动直接从快照开始，回放成本从 O(全部历史) 降为 O(当前 history)。（b8d73ad；`LoadSessionEvents` 截断到最近快照，`loadAllSessionEvents` 保留全量审计入口）
- [x] **keepRecent 提升**：默认值 4 → 8，覆盖两个完整 turn，减少对 LLM summary 质量的依赖。（b8d73ad）
- [ ] **`/recompact` 命令**：summary 是单点失败；允许从 JSONL 原始事件重建完整历史后用更好的 prompt 重新摘要一次。
- [ ] **JSONL 轮转归档**：snapshot 写入后把旧事件归档到 `<session>.<n>.jsonl`，主文件只保留 snapshot 起的新数据，避免长期会话文件无限增长。

### 🧬 P5：Agent RSI — 双飞轮自我改进闭环（总纲见 `docs/RSI_BLUEPRINT.md`，详设见 `docs/RSI_DESIGN.md`，论文笔记见 `docs/RSI_NOTES.md`）

- [x] **M0 — 版本化 Harness 表面外置**：`harness/{system_prompt.md,config.json,embed.go}` 作为单一事实来源内嵌并支持 `-harness` / `PAGENT_HARNESS_DIR` / `~/.config/pagent/harness` 覆盖（禁 CWD 探测），`flag.Visit` 严格优先级、`DisallowUnknownFields` + 全字段校验、短 SHA-256 指纹。
- [x] **M1a — Trace 旁路 Schema + 并发评测与标定引擎**：旁路 `origin`/`origin_subtype` + `EventStep`/`EventTurn` + `TurnRequest.Temperature` + `ArtifactStore.SetKeepOnClose`；`internal/rsi/{task,grader,trace,runner,evaluate,calibrate}.go` 与 `cmd/rsi {smoke,eval,baseline,calibrate}`。
- [x] **M1b 准备**：交互式会话默认本地落盘，`rsi analyze` 汇总工具异常、重复调用、护栏和 Token 用量。
- [x] **M1b 试跑**：基于 3 类脱敏案例建立通用训练集（8 题）、专项训练集（6 题，3 题与通用集重合）和独立留出集（5 题，含 2 题无工具哨兵）。DeepSeek Flash Responses high 已跑通 `baseline`、`eval` 与 `calibrate`，详见 [评测记录](eval/README.md)。
- [x] **首次 RSI 检索实验** 在冻结专项集对比单文件截断提示、补读覆盖率、通过率及 Token 用量，见[实验报告](eval/rg-experiment.md)。
- [x] **RSI 02 计算校验** 逐键核对规则已纳入默认提示，两道重点题从 3/12 到 10/12，专项集从 24/36 到 32/36。见[实验报告](eval/calculation-experiment.md)。
- [x] **M1b 扩题** 从本地 `/learn` 案例扩出 6 题，另从 Modao Pi 故障信号生成 3 题。分别完成首轮标定，见[专项扩题与会话分析](eval/trace-expansion.md)。
- [ ] **M1b 验收** 积累 pagent 真实日常 Trace 后复核 Top 3 失败模式，按证据调整并重新冻结专项集，跨轮验证通过率稳定在 25%–75%。
- [x] **M2 钩子内核与静态检查** 4 个钩子、默认空实现、`ToolRegistrar`、`read_skill`、护栏上限、外置门控测试与 `rsi lint` 已实现。见 [M2 说明](docs/M2.md)。
- [x] **RSI 03 收尾复核** 用 `BeforeComplete` 比较全面和选择性复核。定向检索修正 3 份历史错误，专项集增益未超过噪声阈值，保留为实验。见[复核报告](eval/review-experiment.md)。
- [ ] **M2 后续验收** 确立含 M2 的可信基线，在隔离工作树中验证候选改动范围。复核 `/learn` 三道防腐闸与脱敏抽象模式，补充 Auto-Learn Delta 草案。
- [x] **M3a 自动筛选引擎** 已实现配对筛选、预算调度、Git 改动核验、SIM 账本和故障重测。用 10 组、153 对历史记录离线复算。详见 [M3a 报告与测试范围](docs/M3a.md)。
- [x] **M3b 演化主循环与首轮** 已串联分析、提案、双层 Critic、一次修订、隔离工作树门控、评测、筛选与留出审计。首轮候选在实验分支晋级。见 [M3b 报告](docs/M3b.md)。
- [x] **M3b 第 2–3 轮** 完成原版同期复测、`retry-origin` 失败复算与真实 L2 分组汇总钩子试验。两轮均未晋级。见[多轮报告](docs/M3b-rounds-2-3.md)。
- [x] **M3b 第 4 轮** 完成 BeforeComplete 一致性校验、实际触发子集评估和合成故障回放。专项集无触发，未晋级。见[第 4 轮报告](docs/M3b-round-4.md)。
- [x] **M3b 第 5 轮** 完成 L2 计算工具评测、经验导出、模型与预算配置、工程验收和技能修订。两次调用都正确，收益未通过筛选。见[第 5 轮报告](docs/M3b-round-5.md)。
- [x] **M3b 第 6 轮** 从五轮失败提炼并评测 Skill，核验实际读取，加入独立跨任务迁移、初始模板对照与追加诊断。候选未晋级。见[第 6 轮报告](docs/M3b-round-6.md)。
- [x] **M3b 第 7 轮** 固定两版 Skill 的加载条件，交替运行两种顺序，核对每步系统提示和工具定义，分开检查新题、旧题和难题。见[第 7 轮报告](docs/M3b-round-7.md)。
- [x] **M3b 第 8 轮** 重查真实会话，加入 12 道开发题，复算 36 份自然首稿和 12 份受控漏项。单条版本证据经验进入复验，复核默认关闭。见[第 8 轮报告](docs/M3b-round-8.md)。
- [x] **M3b 第 9 轮** 加入按需复核、12 道新开发题和受控证据缺口测试。固定复核没有修复自然错答，按需复核在受控测试漏掉一次修复，保持默认关闭。见[第 9 轮报告](docs/M3b-round-9.md)。
- [x] **M3b 第 10 轮** 完成字段映射、状态重建与证据检查的八组配对复核和自动筛选。字段与状态合用修正唯一的自然错答，成本超限。七个候选均移出复验清单。见[第 10 轮报告](docs/M3b-round-10.md)。
- [x] **M3b 稳定性复测** 实现 `rsi confirm` 正反顺序复测、独立留出审计及离线复核。旧提示复测两批和一次独立新提案均未通过筛选。见[M3 验收记录](docs/M3-acceptance.md)。
- [x] **M3b 非格式纠错诊断** 按完整操作身份分析工具失败与恢复，分开记录生成触及上限及工具未补读。完成 3 批状态重建、跨页证据和冲突行号对照，见[评测结果](docs/M3b-outcomes.md)。
- [x] **M3b 按需经验加冲突行号** 完成两批新首稿、同类与通用留出审计，离线检出 6/9 份剩余矛盾。第二批有强制收尾，未启用。见[双批报告](docs/M3b-stability.md)。
- [x] **M3b 确定性二次校验和缺页补读** 上轮 9 份遗留错答均修复。两批新专项和同类留出合计多通过 11 份，通用集未触发。见[二次校验报告](docs/M3b-final-check.md)。
- [x] **M3b 开发任务复核** 12 道 Go 题覆盖漏改、误报、依赖和复验。受控三组各修复 12/12，36 份自然首稿均无内容错误。见[开发任务报告](docs/M3b-dev-check.md)。
- [ ] **M3b 稳定收益验收** 尚无同一自动候选在两批新对照上均通过筛选和独立留出审计。保留原门槛。
- [x] **M3c 经验管理与持续学习** 完成本地观察、草稿修订与合并、独立验证、确认启用、停用与回滚。两版矛盾复核均未通过启用条件。见[M3c 评测](docs/M3c.md)。
- [x] **M3c 后续验证** 第三版在新题上修正 5/9，未改错，达到固定复核的 20/24，节省 31.22% Token。真实构建与测试恢复、隔离日志启停与回滚均已验证。见[第三版报告](docs/M3-acceptance.md)。
- [x] **M3d 连续进化实验** 完成 124 道真实单测覆盖题、20 轮自主提炼和 10 组历史补丁影响预测，见[实验报告](docs/M3d.md)。
- [ ] **M3d 稳定收益** 两批独立留出均未通过。跨多个批次核对相对首稿与通用复核的新增内容修复、误改和成本，扩展跨仓库可执行修复。
- [x] **M3e 经验价值试跑** [VibeMemBench 两题三组](eval/experiments/m3e/pilot.md) 自动组少用工具，成功率打平。未证明稳定收益。
- [ ] **M3f 提炼质量** [首次迁移](eval/experiments/m3f/README.md) 和[增量修订](eval/experiments/m3f-delta/README.md) 已完成。旧规则得以保留，留出题未见收益。[逐项复核](eval/experiments/m3f-apply/README.md) 暴露漏读和引用错位。下一步在具体矛盾处做有限反馈，独立测量修正率。
- [x] [M3g](docs/M3g.md) 手动与自动学习共用当前上下文，保留独立学习、队列和恢复。
- [x] [M3h](docs/M3h.md) 增量合并、冲突处理、版本与回滚。
- [x] [M3i](docs/M3i.md) 检索、读取、采纳和反馈记录。[M3j](docs/M3j.md) 按实际执行轨迹复核经验效果。
- [x] [M4a](docs/M4a.md) 两级经验与按需案例。[M4b](docs/M4b.md) 整册整理和独立审查。
- [x] [M4c](docs/M4c.md) 交付前证据复核。[M4d](docs/M4d.md) 追踪方法效果与反例。
- [x] [M4e](docs/M4e.md) 默认路径通用化。[M4f](docs/M4f.md) 任务优先复盘、多提案及查漏。
- [x] [M4g](docs/M4g.md) 共享与私有版本管理。[M4h](docs/M4h.md) 外部来源、继承与同步。
- [x] [M4i](docs/M4i.md) 检索与采纳复核。[M4j](docs/M4j.md) 主动发现重复、冲突和碎片化。
- [x] [本地策展与导出](docs/RSI_EXPORT.md) 只读会话，输出 SFT 和 Step-DPO。
- [ ] 长期收益与跨模型复验。核对陌生任务上的漏检和干扰、重复错误率与成功成本。
- [x] [M5a/b](docs/M5.md) Loop 过程纠错与跨压缩工作记忆。
- [x] [M5c](docs/M5.md) 用同轮和跨轮实际结果检验经验，区分当轮贡献与后续支持或反例。
- [x] [M5d](docs/M5.md) 复盘改稿引入的错误，按证据修订经验、合并重复方法、调整归属和下沉案例。
- [x] [M5e](docs/M5.md) 跨会话跟踪关键决策、错误、用户指导和成本，修订旧方法后单独观察新证据。
- [x] [M5f](docs/M5.md#m5f-中断复盘) 中断后按已验证的证据修订旧方法、合并冗余，单独跟踪局部改善和重复错误。
- [x] [M5g](docs/M5.md#m5g-跨步证据链) 跨步骤核对局部决策，区分复测和重复错误，新增前对照相关旧方法，允许单独保存中间案例。
- [ ] **后续专属模型训练** 用验收后的样本训练、留出评估，换代后复核经验的增量价值。
