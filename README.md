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
  - **`LoopGuard`**：步数上限、可选的加权 Token 预算软阈值（默认关闭，启用时预留 15% 给无工具收尾）、SHA-256 规范化指纹（`json.Decoder.UseNumber()` 保 64 位大整数精度）拦截原地死循环与 A-B-A-B 乒乓循环。
  - **`ExecuteParallel`**：无锁预分配并发、工具存在性检查、`json.Valid` 校验、独立超时与 `defer recover()` 防 panic，严守 N-for-N `CallID` 强配对铁律。
  - **`OutputGuard` + `ArtifactStore`**：行数 + 字节数双阈值判定、UTF-8 Rune 边界安全头尾截断、不透明 `artifact_id` 落盘与 `read_artifact` 按行精读。
  - **JSONL 持久化 + 安全压缩**：崩溃安全追加写，优先按真实用户回合切分。单轮长任务只在整批工具结果返回后切分，原始日志保持追加写。
- **Skill 渐进式披露（`internal/skill`）**：启动期仅扫 `skills/*/SKILL.md` 的 YAML frontmatter 元数据并按名称排序拼入 SystemPrompt；命中任务时由模型按需用 `read_skill` 读取完整步骤。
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
go build -o ./bin/rsi ./cmd/rsi
go build -o ./bin/demo-mcp-server ./cmd/demo-mcp-server
```

执行 `./install.sh` 统一构建并安装 `pagent`、`demo-mcp-server`、`pagent-rsi` 到 `~/.local/bin`，逐个原子替换并校验。`rsi` 短名若已被其他程序占用则保留原状。可用 `PAGENT_BIN_DIR` 指定目标目录。

日常统计和导出使用 `pagent-rsi analyze` 和 [`pagent-rsi export`](docs/RSI_EXPORT.md)。运行 `pagent-rsi exp help` 查看历史实验，原先的顶层实验命令仍可用。

### 3. 启动交互式 Bubble Tea TUI

默认配置在 `harness/config.json`，`provider` 为 `responses:deepseek-flash`，`thinking` 为 `high`。临时切换可用 `-provider responses`（原 Responses 默认模型）、`-provider chat:deepseek-flash`、`-thinking off` 或会话里的 `/model`、`/thinking`。

当目标模型与 `OPENAI_CHAT_MODEL` 相同、设有 Chat Base URL 且与 `OPENAI_RESPONSES_MODEL` 不同时，Responses 请求从 Chat 配置成对获取地址与凭证，使用该地址下的 `/responses`。共享网关需要支持此端点。其余情况使用 Responses 配置。Flash 对话按 [DeepSeek Responses 文档](https://api-docs.deepseek.com/zh-cn/guides/responses_api/) 全量重放，不发送 `previous_response_id` 和通用 `web_search`。`rsi eval` 和 `rsi baseline` 也从所选 Harness 读取默认模型和档位，可用 `-policy` 和 `-thinking` 覆盖。

```bash
# 交互终端默认启动全屏 Bubble Tea TUI（支持流式思考/正文、工具卡片、鼠标/PgUp/PgDn 滚屏、Ctrl+T 折叠思考、Esc 中断单轮）
./bin/pagent \
  -root . \
  -skills skills \
  -mcp mcp.example.json

# 如需关闭全屏 TUI 回退到行式终端 REPL，可加 -tui=false
```

#### 自动保存与继续会话

全屏 TUI 按帧合并增量，保留滚动位置。触发证据复核时，`DRAFT` 为未核验预览，`REVIEW` 显示复核进度和耗时，完成后原位显示最终答案。并行工具卡按调用顺序排列，逐项显示进度。行式输出只发布复核后的答案。

交互式终端（TUI 和 `-tui=false`）每次启动新会话，默认按 `-root` 的真实路径分组，保存到 `~/.config/pagent/sessions/<工作区哈希>/`。从其他目录启动时指定相同的 `-root` 即可看到原列表。只打开列表就退出或切换，空会话会自动清理。

- `/sessions` 按最近修改时间列出同工作区的其他会话，仅显示编号、时间、ID 和大小。输入 `/sessions 1` 选择刚才列表中的第一条，也可用 `/sessions <完整 ID>`。其他终端正在使用的自动会话会拒绝切换。
- 切换后用 `/history` 查看历史，`/usage` 查看累计用量。保留当前模型、技能和工具配置，重载目标会话的工具输出。清空会话授权，原先的 auto 和 yolo 模式切回 ask，readonly 保持不变。
- 敏感任务用 `pagent -auto-session=false`。管道和 `-p` 默认不自动保存，可用 `-auto-session` 开启。显式 `-session .artifacts/demo.jsonl` 始终优先，只读写指定日志及配套输出目录，不使用自动列表。

**隐私**　日志是本地明文，可能包含提示词、模型回答、DeepSeek 多轮工具调用所需的 reasoning_content、工具参数、工具输出和错误中的敏感信息。自动会话目录权限为 0700，文件为 0600。原始图片和附件字节不随消息回放。保存与分析本身不发起模型调用，恢复后继续提问会把历史交给当前模型。`/reset` 只追加重置事件。磁盘记录不会自动过期，彻底清除时请在关闭会话后同时删除对应的 `<ID>.jsonl` 和 `<ID>.artifacts/`。

#### 长任务的上下文窗口

在个人 `harness/config.json` 配置 `compaction.model_windows`，键为 TUI 显示的完整协议名（如 `openai_responses`、`openai_chat`、`anthropic`、`gemini`）组成的 `provider:model` 或模型名，值为正整数。优先用前者，再与 `max_context_tokens` 取较小值。没有匹配项时只用全局值，程序不推测模型窗口。可按实际服务限制设置，例如 `{"schema_version":1,"compaction":{"model_windows":{"my-model":128000}}}`。

默认按窗口的 70% 触发。换模型、恢复会话后沿用最近的输入计量，工具刚返回时再估算未计入的结果长度。跨轮保留近期对话，轮内保留原始请求和完整工具配对。服务端明确拒绝超长输入时，能安全压缩才重试同一步一次。摘要失败会提示并保留原历史。`-auto-compact 0` 关闭自动压缩和超窗重试，仍可手动 `/compact`。

#### 本地 Trace 统计

```bash
./bin/rsi analyze                        # 当前工作区全部自动会话
./bin/rsi analyze -all-workspaces        # 汇总本机各工作区的 pagent 自动会话
./bin/rsi analyze -root /path/to/project
./bin/rsi analyze -in .artifacts/demo.jsonl
./bin/rsi analyze -pi-dir "$HOME/.modao/agents/pi/sessions"
```

统计包含压缩和重置前的事件。每轮同名且参数规范化后相同的工具调用从第二次起计入 `repeated_calls`。工具返回的 `is_error` 计入 `tool_errors`，护栏拦截、审批拒绝、取消分别计入 `blocked`、`denied`、`canceled`。整轮熔断计入 `guard_stops`。旧日志缺少旁路标注时只能按已有事件统计。输出仅含汇总数字。

工具超时、命令非零退出、结果截断和后续读取对应工件分别计数。`same_tool_success_after_error` 仅表示同一轮内该工具报错后又有成功调用，不能证明原问题解决。`-all-workspaces` 只检查标准自动会话目录，手动保存的日志用 `-in` 指定。

`-pi-dir` 单独读取本地 Modao Pi 会话，按错误事件、涉及的会话和用户轮次汇总，并按固定的工具类别报告结果总数和错误分布。它不输出会话文本或原始工具名，也不并入 pagent 的统计。一次用户请求可能经历多次失败再恢复。

#### 从当前会话学习

[M4e 通用化与架构精简](docs/M4e.md) 将具体操作留在 Skill 和 Case 中。模型决定怎样解决问题和何时修正经验，程序核对执行状态、引文和版本。用 `-skills` 额外加载指定的项目包。

[M4f 任务复盘](docs/M4f.md) 先还原用户目标、成功标准和解决方法，再决定经验归属。一轮可同时新建和修订多份 Skill，分别核验、确认，并独立查漏。复盘和查漏会增加模型调用。可用 `learning.task_review: false` 切回单提案流程。

[M4g 统一个人经验库](docs/M4g.md) 默认同时加载当前工作区的私有经验和经用户确认的共享经验。用 `pagent skills list` 看范围和版本。用 `pagent skills share NAME` 预览，`pagent skills -apply share NAME` 共享整份 Skill、历史和案例。用 `unshare` 收回到当前工作区。用 `pagent skills -apply import NAME` 从旧库只导入最新快照，原件保留。`pagent -learn-scope global` 仍可访问旧库及原待审记录。

[M4h 项目 Skill 来源与合并](docs/M4h.md) 将项目包、个人经验和衍生经验纳入同一目录。用 `pagent skills list` 或 `/skills` 查看来源，`pagent skills updates` 检查已安装项目原件的变更。`/learn --sync NAME` 会比较旧上游、个人版和新上游，由模型提出合并方案。确认后保留个人案例和版本历史，项目原件不变。

排障完成后输入 `/learn`，也可以用 `/learn 重点记下如何排除重复投递` 指明方向。默认复用当前会话前缀，`/learn --independent` 保留独立整理模式。两种方式都沿用会话的模型和思考配置。

交互终端默认会在多步调查、工具报错后恢复或压缩前有证据时自动发起复盘，会产生额外模型费用。自动复盘默认完成所有复核阶段，没有总请求次数上限。通过逐条核验、无冲突且无同名待审稿的工作区私有 Skill 修订会自动保存，显示版本和回滚命令。将 `learning.auto_merge` 设为 `false` 可恢复逐份确认。新建、手动学习、共享和项目来源仍需确认。TUI 中按 `Y` 确认、`N` 或 `Esc` 暂缓、`Ctrl+L` 重新打开，也可用 `/learn --review` 查看。暂缓确认后，后续符合条件的回合仍会自动复盘。同一会话内对同一 Skill 的兼容修订会在本地合并、去重，冲突项单独保留。不同 Skill 分别确认。学习输出默认上限为 32,768 Token，截断后立即重试一次。用 `/learn --status` 查状态，`/learn --retry` 从原上下文恢复失败任务，`/learn --dismiss` 取消或丢弃。用 `pagent -auto-learn=false` 只保留手动学习。详见 [M3g 会话学习](docs/M3g.md)。

[M4i 经验检索与整理](docs/M4i.md) 支持模型用 `search_skills` 在当前目录找经验，按需阅读 `pagent-skill-guide`。`/learn` 可以对照多份手册。用 `/learn --manage 整理重叠的排障方法` 预览跨手册合并或可回滚的归档。`/learn --stats 名称` 分开显示采纳回合、引用动作和模型对效果的判断。

[M4j 学习时主动整理](docs/M4j.md) 让 `/learn` 和自动学习在复盘时比较相关手册。用 `/learn --suggestions` 看合并、修订和归档建议，用 `/learn --manage @ID` 复核具体差异。确认任务经验不会同时应用整理建议。

[M5a/b 过程纠错与工作记忆](docs/M5.md) 在正常工具循环里按需提醒模型检查目标与反证，压缩时保留验证结果、排除依据和未决条件。Harness 中 `progress_review_after_tools` 默认 6，设 0 关闭过程提醒。此机制不新增独立模型请求。

[M5c 后续结果检验](docs/M5.md) 在已有上下文复盘中对照方法原文与后续观察。用 `/learn --stats NAME` 查看后续支持与反例计数。计数只供模型参考。

[M5d 经验质量治理](docs/M5.md) 让模型对照原始观察复盘错判，包括复核时新引入的错误。复核会比较已有方法、案例和本批提案。发现重复可以跳过，放错位置的经验可以重新选归属，修订、合并或下沉案例。自动学习仅把本轮观察作为新证据。

[M5e 跨会话决策跟踪](docs/M5.md) 用 `/learn --stats NAME` 对照同一方法在不同会话中的选择、错误、用户指导和用量。用 `/learn --timeline NAME` 查看决策步骤和修订后有没有新的验证。

[M5f 中断复盘](docs/M5.md#m5f-中断复盘) 允许依据已核验的中间结果修订、合并旧方法。`/learn --stats` 和 `/learn --timeline` 分开显示局部改善与重复错误，未完成的任务不计为成功。

[M5g 跨步证据链](docs/M5.md#m5g-跨步证据链) 让模型对照决策、执行和后续验证，区分重复犯错、刻意复测与有效调整。新增前对照相关旧方法，可修订、合并或单独保存中间案例。

**两级经验**。`read_skill` 返回方法论和少量案例线索。整册整理后，Agent 可用 `read_skill` 的 `topic` 参数查阅具体操作原文，也可按当前症状调用 `read_case` 获取一个案例，核对反例和验证步骤。`/learn --organize 名称` 通读整册，跨经历提炼共用方法、合并重复步骤、提取典型案例，再独立复核遗漏。默认由用户发起整册整理。需要周期整理可设置 `learning.organize_every` 为正整数。详见 [两级经验](docs/M4a.md) 和 [整册归纳](docs/M4b.md)。

**收尾开关**。日常 CLI 默认按步数上限收尾，持续统计 Token。`pagent -budget-stop` 或在个人 Harness 设 `guard.budget_stop` 为 `true` 可开启加权预算收尾。显式指定 `-budget 数值` 也会开启，`-budget-stop=false` 优先。关闭后长任务可能产生更多费用。上下文压缩、单次输出上限和步数限制独立生效。

达到单次提问的步数上限时，若本轮有可核对的工具结果，程序会在收尾后立即安排复盘，独立提取中间方法、踩坑和已排除的假设。确认这些经验不会给未完成回合打上成功标签。预算熔断、工具被拒或拦截、回答截断等情形仍跳过自动复盘。

新提炼的规则和案例默认由模型批量复核一次，逐条保留、修正或剔除，再由程序重新核对引文。详见 [增量经验复核](docs/M4e.md#增量经验复核)。已有 Skill 会按条修订。审阅时可核对原文、证据和适用范围。冲突未解决时保留旧版本。用 `/learn --history 名称` 查版本，`/learn --rollback 名称 v1` 恢复，`/learn --disable 名称` 停用个人版本。详见 [M3h 增量合并与回滚](docs/M3h.md)。

交互会话默认跟踪经验的推荐、读取、引用和检查结果。`/learn --stats` 查看当前工作区的累计记录，`/learn --timeline` 按天查看首次应用步骤、工具调用和 Token。可以用 `/learn --feedback 名称 helpful` 确认上一轮读过的经验有帮助，或用 `stale`、`misleading`、`irrelevant` 指出问题。用 `-skill-feedback=false` 关闭。详见 [M3i 日常反馈](docs/M3i.md)。

[轨迹复核](docs/M3j.md) 在上下文学习时检查 Agent 读完经验后实际做了什么。即使没有填写 `skill_use`，仍可按规则、操作、结果和最终结论的对应关系推断经验效果。`/learn --stats` 和 `/learn --timeline` 分开显示显式引用、推断结果和人工反馈。经验修订仍须确认。

#### 可选的自我纠错

[M4d 方法筛选](docs/M4d.md) 在 `/learn --stats` 和 `/learn --timeline` 中区分操作匹配、结果重合和用户后续补充的线索。通过复核的方法证据可以跨版本沿用。有新反例时可提前复盘。历史计数供模型参考，程序不会据此要求停用某条方法。

交互会话默认启用 [M4c 证据复核](docs/M4c.md)。提问时固定相对时间的参考点。本轮至少 6 次成功的工具返回后，若预算允许，交付前用当前模型额外复核一次。使用 `-evidence-review-min-tools 0` 关闭。下列显式复核模式优先，不叠加。

默认构建保留通用复核。复现实验时用 `go build -tags experiments -o ./bin/pagent-exp ./cmd/cli`，以下 `-review-on-demand`、`-experience`、`-review-dev` 和 `-verify-outcomes` 仅在该构建中可用。

用 `./bin/pagent-exp -review-on-demand` 在本轮仍有证据缺口时复核一次。它检查搜索截断后未覆盖的范围、验证请求中未读的资料，以及没有相应命令结果支持的测试或构建成功声明。分段读齐或明确只要前几条时可以跳过范围检查。证据齐全仍可能推算出错。该功能默认关闭，开启后会等最终答复再展示正文。

用 `pagent -self-review` 在交付前增加一次只读复核，也可用 `pagent -self-review -review-rule "核对测试覆盖的提交是否就是待合并版本"` 追加一条经验。首稿仍按当前权限执行，复核阶段禁止写操作和命令，共用本轮预算。终端只展示最终答复，保存的会话会保留首稿和复核。此功能默认关闭，会增加模型调用，无法撤销首稿阶段已执行的操作。

评测命令和实测结果见 [M1b 评测记录](eval/README.md)、[检索实验](eval/rg-experiment.md)、[计算校验实验](eval/calculation-experiment.md) 和 [专项扩题与会话分析](eval/trace-expansion.md)。运行 `rsi smoke -tasks eval/focused-v2 -assert-fixture-unchanged` 可以离线检查新专项集。

#### M2 钩子检查

默认钩子不改变模型请求。`rsi lint` 检查钩子源码，`rsi lint -base <可信提交>` 额外检查相对该版本的改动范围。钩子权限、超时回退与门控测试见 [M2 说明](docs/M2.md)。

[RSI 03 复核实验](eval/review-experiment.md) 用同一条轨迹对比首稿与最终答案，并回放历史合成题。全面复核、选择性复核及收紧后的规则均可单独构建，日常默认关闭。

[M3a 自动筛选](docs/M3a.md) 提供离线判定、历史账本和故障重测。构建 `go build -o ./bin/rsi ./cmd/rsi` 后运行 `python3 -B eval/replay_selection.py`，可离线复算前三轮实验。10 组对照中只有 RSI 02 通过筛选。

[M3b 自动演化](docs/M3b.md) 用 `rsi run` 在独立工作树中完成分析、提案、审查、修订、评测和有条件的本地快进。首轮专项集从 12/18 提高至 14/18，加权用量下降 14.62%，通过降本筛选。运行 `python3 -B eval/replay_m3b.py` 可离线复算。启动新一轮会调用真实模型。

[经验学习路线](docs/RSI_DESIGN.md) 优先验证历史经验是否帮助模型完成下一个开发任务。M3g 打通日常会话学习，M3h 处理经验冲突与版本，M3i 跟踪读取、引用与反馈，M3j 核对实际执行轨迹，M4 检查跨项目和跨模型迁移。

[M3d 连续自主进化](docs/M3d.md) 在真实 Go 测试上连续运行 20 轮，2 次晋级。冻结经验在跨包留出上通过 31/40，通用复核 33/40，历史补丁影响预测均为 9/10。未达到稳定收益门槛，保留默认配置。

[M3b 开发任务复核](docs/M3b-dev-check.md) 通过 `./bin/pagent-exp -review-dev` 显式启用。单独列出 `验证命令：go test ./...` 和可选的 `修改文件：a.go, b.go`。漏改、全量检查失败或修改后未复验时，在原权限和预算内最多追加一次修复提示。

[M3b 复核后的确定性校验与补页](docs/M3b-final-check.md) 在新专项上从 42/48 提至 48/48，同类留出从 25/30 提至 30/30。相对行号复核没有增加模型步数或 Token，共增加 27 次本地只读调用。通过 `-review-on-demand -verify-outcomes` 显式开启，适用于有限的无序 CSV 状态查询。

[M3b 冲突行号双批复测](docs/M3b-stability.md) 用 `rsi confirm-review` 比较相同首稿上的两种按需复核。专项合计从 30/48 提到 39/48，内容纠错从 6/24 提到 15/24，Token 减少 11.40%。第二批一对复核触及步数上限，保留否决，默认关闭。

[M3b 非格式纠错实验](docs/M3b-outcomes.md) 将同名工具成功、相同操作重试和任务验收分开。用 24 道开发题、72 份自然首稿检查复合键和状态覆盖，比较通用复核、经验提示和附带源行号的提示。只在本轮可见证据中定位矛盾，默认关闭。

[M3 验收记录](docs/M3-acceptance.md) 汇总稳定性复测和第三版经验验证。按需复核从 15/24 提升到 20/24，比固定复核节省 31.22% Token。旧提示两批复测及独立新提案均未通过筛选，日常默认不变。

[M3c 经验生命周期与矛盾复核](docs/M3c.md) 用 `rsi experience` 管理本地观察、草稿、独立验证、确认启用、停用和回滚。`pagent -experience <日志>` 只加载已确认的活动版本。第二版按需复核通过 19/24，比固定经验少过一次，Token 节省 50.17%。两版均未启用。

[第 10 轮经验组合与淘汰](docs/M3b-round-10.md) 在同一批首稿上比较八种复核。字段映射与状态重建合用将通过数从 23/24 提至 24/24，但每次通过加权成本比通用复核高 10.33%，超过预设上限。七个候选均未进入复验。执行 `python3 -B eval/replay_m3b_r10.py --details` 可离线复算。

[第 9 轮按需复核](docs/M3b-round-9.md) 新增 12 道开发题。自然首稿与所有复核策略均通过 33/36。修正多文件截断误报后，按需策略在新题上没有触发。独立受控诊断中修正 6/7 份错答，也改错 1 份正确答案。

[第 8 轮单条经验与自我纠错](docs/M3b-round-8.md) 用 12 道开发题比较同一首稿的四种复核。仅版本证据组修正了唯一的自然错答，通过数从 35/36 到 36/36，完整 Token 增加 119%。保留为复验候选。

[第 7 轮 Skill 正文复测](docs/M3b-round-7.md) 用 `rsi skill-pair` 固定加载两版经验，交替执行 120 次评测。新题通过次数从 20/24 到 18/24，未观察到稳定迁移收益。

[第 6 轮 Skill 自动演化](docs/M3b-round-6.md) 从历轮失败提炼操作步骤，按实际读取情况核算效果。用 `-skill` 从可信模板创建技能或修订现有技能，用 `-transfer-split` 测试独立迁移集。本轮候选未晋级。

[第 5 轮计算工具与经验迁移](docs/M3b-round-5.md) 支持分组、按键去重、计数和求和。通过率从 13/18 到 16/18，加权用量增加 10.23%，未晋级。用 [rsi.json](rsi.json) 配置评测，默认跟随 harness。用 [eval/experience.md](eval/experience.md) 或 `rsi lessons -history <账本>` 迁移经验。

[第 4 轮确定性校验](docs/M3b-round-4.md) 使用 `rsi run -hook reconcile-totals` 核对分组计数与小计。专项集无实际触发，候选未晋级。独立故障诊断中检出并修正 8/12 份错误，4 份相互抵消的错误未检出。

[第 2–3 轮与首轮复测](docs/M3b-rounds-2-3.md) 复现了首轮的降本方向，两版新候选都未晋级。`rsi run -hook grouped-totals` 支持受限的分组汇总实验，`python3 -B eval/replay_m3b_followup.py` 分开统计触发与未触发的任务。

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
- `/learn --help` 查看分组帮助。后台学习按需补读和复核。中断或压缩前只采纳有证据支持的中间经验，局部效果跟踪复用现有提案请求。
- `/tools`：查看按 Prefix Cache 顺序注册的全部本地 + MCP 工具
- `/usage` 展开最近一轮各步的输入、缓存读取、未命中、写入和命中率，并显示本轮汇总、会话总计与加权用量。
- `/sessions [编号或ID]`：列出或恢复当前工作区的自动会话
- `/history`：查看规范消息流与每条消息附带的 `ProviderMeta`
- `/compact`：手动将前段历史折叠为结构化摘要（并写入 JSONL）
- `/reset` 清空当前对话历史、审批授权和最近一轮数据，保留会话累计用量。
- `/exit`：退出并清理子进程与临时 Artifact 目录

---

### 缓存命中率

TUI 底栏的 `Last` 是当前或最近一轮最后一次已完成的主模型调用，`Turn` 汇总该轮的主模型调用（含自动续写），`Session` 包含整份会话中已记账的调用，包括压缩和审批等辅助调用。`In` 和 `Out` 是会话累计输入与输出，`Think` 已计入输出。窗口收窄时先省略快捷键和推理量，极窄时用 `L/T/S` 简写。

命中率为 `Cached / (Cached + Miss + Write)`，按输入 Token 加权。没有输入记录时显示 `—`，有输入但未命中时显示 `0.0%`。手动压缩与切换会话后仍可通过 `/usage` 查看对应会话的最近一轮明细。

### 检索结果的完整性

`rg_search` 默认每个文件返回 50 条匹配行，`max_results` 上限是 200。只有确认存在下一条匹配时，结果开头才显示 `[rg_search truncated: ...]`，并为每个受限文件给出从首条遗漏匹配开始的 `read_file` 行区间。默认建议读 119 行正文，为文件头预留一行。读取时以返回的文件总行数为准，按需继续翻页。

`[output truncated: ...]` 表示已返回的内容又因总行数或字节限制被折叠，可用 `read_artifact` 取回。检索上限之外的匹配要回到源文件继续读取。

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
