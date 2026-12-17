# pagent 核心机制详解

> 覆盖范围：HITL 审批流程、上下文治理、会话持久化（JSONL Checkpoint）、暂停与恢复。
> 读者：在此代码库上继续开发的工程师。

---

## 1. HITL — Human-in-the-Loop 审批门禁

### 1.1 整体流程

```
RunTurn 主循环
  │
  ▼ 模型返回 ToolCalls
LoopGuard.PartitionCalls          ← 死循环检测，拦截重复调用，保留 CallID 合成错误回包
  │
  ▼ allowed / blocked
ApprovalGate.ApproveCalls         ← HITL 核心，按当前 mode 对 allowed 逐个审批
  │
  ├─ ModeYOLO  → 全部直接放行
  ├─ ModeReadOnly → 全部拒绝（只读计划模式）
  ├─ ModeAsk   → 每个调用向用户弹窗确认
  └─ ModeAuto  → 先交给 AI 审查官（ProviderAutoReviewer）打分，
                  低风险自动放行，高风险 / 触发硬红线 → 升级为 Ask
  │
  ▼ approved / denied
ExecuteParallel                   ← 无锁并发执行已批准工具
MergeResultsInOrder               ← 按原始 ToolCall 顺序合并所有结果（包括 blocked/denied 的错误回包）
appendMessage(RoleTool, results)  ← 写入 history + 落盘 JSONL
```

### 1.2 四档审批模式

| 模式 | 触发方式 | 行为 |
|------|---------|------|
| `ask` | 默认 / `-mode ask` / `/mode ask` | 每个高危工具弹人工确认卡片 |
| `auto` | `-mode auto` / `Shift+Tab` 循环切换 | AI 审查官先判，低风险自动放行 |
| `yolo` | `-mode yolo` / `-auto-approve` | 全部放行，无需确认 |
| `readonly` | `-mode readonly` | 全部拒绝，仅允许只读工具（`RiskReadOnly`） |

模式在会话中随时用 `/mode <name>` 或 `Shift+Tab` 热切换，不需要重启。

### 1.3 AI 审查官（ModeAuto 路径）

`ProviderAutoReviewer` 用当前 provider 发起一次独立的无工具 Structured JSON 请求，
返回 `{approved: bool, risk: "low|medium|high", reason: string}`。

硬红线（无论 AI 给出什么结论都强制拒绝并升级人工）：
- `rm -rf`、`chmod 777` 等高危命令特征
- 目标路径在 workspace 根目录之外
- exec 命令含 shell 拼接 / 重定向 / `sudo`

网关不支持 Structured JSON 时自动降级为文本解析，仍保持安全兜底。

### 1.4 审批结果的三种决策

| 决策 | 含义 | JSONL 写入 |
|------|------|-----------|
| `AllowOnce` | 本次放行，下次仍要审批 | 正常工具结果 |
| `AllowSession` | 本会话内同 `ScopeKey` 全部放行 | 正常工具结果 |
| `Deny` | 拒绝，模型收到结构化错误回包 | 错误工具结果，`IsError: true` |

**CallID 强配对保证**：无论批准还是拒绝，每个 ToolCall 都必须有对应的 ToolResult
写入 history。若用户在等待审批时 Ctrl+C 取消，代码会为所有 pending 调用补写
`canceled` 错误结果后再返回，防止下一轮请求因孤儿 ToolCall 触发 API 400。

### 1.5 TUI 审批卡片按键

```
[Y] / Enter   允许一次
[A]           本会话放行（同 ScopeKey）
[N]           拒绝
[R]           拒绝并附文字理由（模型会收到理由，可据此调整策略）
Esc           取消本轮 turn（补写 canceled 结果后退出）
```

---

## 2. 上下文治理

### 2.1 Canonical History（规范历史）

`Session` 只维护一份 `[]provider.Message`，角色只有三种：`user / assistant / tool`。
`SystemPrompt` 独立放在每次 `TurnRequest` 顶层，不混入 history，确保各 provider
的前缀缓存（Prefix Cache）稳定命中。

并行工具调用的 N 个结果打包进**一条** `RoleTool` 消息（`ToolResults: [...]`），
各 provider adapter 在发请求前再展开成各自的 wire format：

| Provider | 展开方式 |
|----------|---------|
| OpenAI Chat / Responses | N 条独立 `tool` role 消息，用 `CallID` 对应 |
| Anthropic Claude | 一条 `user` 消息内的 N 个 `tool_result` block |
| Google Gemini | 一条 `user` Content 内的 N 个 `FunctionResponse` part |

### 2.2 会话中途切换 Provider

每条 assistant 消息可选携带 `ProviderMeta`（OpenAI 的 `ResponseID`、
Gemini 的 `ThoughtSignature`），新 provider 检测到类型不匹配时自动忽略，
基于完整 Canonical History 做无状态全量重放，历史不丢失。

### 2.3 Context Compaction（上下文压缩）

触发方式：手动 `/compact` 或 `--auto-compact <token阈值>` 达到水位线时自动触发。

流程：

```
CompactHistory(ctx, provider, history, keepRecent=4)
  │
  ▼ 找安全切分点（对齐到 RoleUser 边界，不切断 ToolCall 配对）
  splitIdx = findSafeSplitIndex(history, keepRecent)
  │
  ▼ 把 history[:splitIdx] 格式化为纯文本 transcript
  ▼ 用当前 provider 发起一次 无工具 纯文本摘要请求
  summary = resp.Text
  │
  ▼ buildCompactedHistory(summary, history[splitIdx:])
     → [User: "[Conversation Summary]\n{summary}"]
     → [Assistant: "Understood..."]
     → history[splitIdx:]（原样保留最近 keepRecent 条）
  │
  ▼ 写入 EventCompaction{DroppedCount: splitIdx, Summary: summary}
  ▼ 更新内存 history
```

**重要**：压缩后的 history 只有 `2 + keepRecent` 条消息发给 LLM，
但 JSONL 文件保留了所有原始消息，回放时可确定性重建。

### 2.4 auto-continue（输出截断自动续写）

模型回复因 `max_tokens` 被截断时（`StopReason == StopMaxTokens`，且无 ToolCalls），
自动追加一条 user 消息：

```
[SYSTEM NOTICE: your previous reply was cut off by the output token limit.
Continue exactly where it stopped, without repeating earlier text...]
```

最多重试 `maxContinuations`（默认 2）次，累积正文后合并为完整 `Answer`。
Anthropic 的 `pause_turn` 也映射到 `StopMaxTokens` 触发相同路径。

---

## 3. 会话持久化（JSONL Checkpoint）

### 3.1 文件格式

每条记录是一行 JSON（`SessionEvent`），追加写，永不修改已有行。
每条事件都带 `schema_version`（当前 1）和 `harness_fingerprint`
（产生该事件的 Harness 版本指纹，来自 `harness/`）。

八种事件类型：

| 类型 | 写入时机 | 关键字段 |
|------|---------|---------|
| `meta` | 新会话首次打开 | `session_id` |
| `message` | 每条 user/assistant/tool 消息产生后 | `message`, `origin`, `origin_subtype`, `tool_results` |
| `usage` | 辅助调用（如 `/learn`、压缩摘要、审批审查）产生账单后 | `usage` |
| `step` | 每次主循环/收尾模型调用后 | `step`（请求参数 + 本步用量 + stop_reason） |
| `turn` | 每次 `RunTurn` 结束（成功、熔断或出错） | `turn`（答案、步数、停止原因、续写次数、耗时） |
| `compaction` | `Compact()` 成功后 | `dropped_count`, `summary` |
| `snapshot` | `Compact()` 成功后紧随 compaction | `snapshot`（压缩后完整 history）, `snapshot_origins` |
| `reset` | `Reset()` 后 | — |

`usage` 与 `step` 携带的账单互斥：同一次模型调用只写其中一种
（主循环走 `step`，辅助调用走 `usage`），回放时二者都累加，不会重复记账。

写入是**同步的、无缓冲的**：`appendTaggedMessage` / `appendStepTrace` / `recordUsage`
每次立即调用 `store.Append`，不等批量攒齐。进程在任意时刻崩溃，已完成事件均已落盘。

### 3.1.1 Trace 旁路标注（origin / outcome）

信封上有两组只落盘、不进入 `provider.Message` 的标注字段：

| 字段 | 取值 | 含义 |
|------|------|------|
| `origin` | `user` | 真实用户输入 |
| | `synthetic` | 内核注入的脚手架消息（目前只有 `continuationPrompt`） |
| | `compaction` | `Compact()` 生成的摘要对 |
| | `hook` | 预留给 L2 钩子注入的消息 |
| `origin_subtype` | `continuation` / `compaction` / `before_complete` | 细分脚手架触发原因；`guard_stop` 只用于识别并丢弃旧版本写入的熔断通知 |
| `tool_results[].outcome` | `executed` / `guard_blocked` / `user_denied` / `ai_denied` / `readonly_denied` / `canceled` | 每条 ToolResult 的处置来源 |

模型输出与工具结果消息不带 `origin`（零值即未标注）；旧文件没有这些字段时
按未标注处理，回放行为不变。这些标注是后续导出 SFT / Step-DPO 训练数据时
剥离脚手架痕迹的依据（见 `docs/RSI_DESIGN.md` 第 5 节）。

### 3.2 崩溃修复：repairTornTail

`OpenSessionStore` 用 `O_RDWR|O_APPEND` 打开文件后立即执行修复：

```
从文件末尾向前扫描，找最后一个 '\n' 之后的尾片段：
  ├─ 完整 JSON 缺换行（进程在写完 JSON 但写 '\n' 前崩溃）
  │    → 追加一个 '\n'，保留该事件
  └─ 截断的 JSON（进程在序列化中途崩溃）
       → Truncate 到最后一个 '\n'，丢弃残片
```

不做这步，下次追加写会把新事件拼接到残行后面，形成文件**中部**的损坏行，
导致 `LoadSessionEvents` 解析失败、会话无法续跑。

### 3.3 回放：ReplaySessionEvents

`NewSession` 检测到有 store 时调用：

```go
events, lastTurnSeq, _ := store.LoadEventsWithTurnSeq()  // 逐行解析整份文件，截取到最后一条 snapshot
restoredID, history, usage := ReplaySessionEvents(events)
s.history = history
s.totalUsage = usage
```

`ReplaySessionEvents` 状态机：

```
meta        → 恢复 sessionID
message     → 追加（追加前若上条是未配对 assistant ToolCalls，先 healDanglingToolCalls）
usage       → 累加
step        → 累加 step.usage（与 usage 互斥，同一次调用只写其一）
compaction  → healDanglingToolCalls + buildCompactedHistory(summary, history[DroppedCount:])
              （不重跑 LLM，确定性重建）
snapshot    → 用 snapshot 整体替换 history（LoadSessionEvents 已从最后一条 snapshot 截取）
reset       → history = nil
turn        → 终态摘要，不参与 history 回放
```

回放只关心 `message` / `usage` / `step` / `compaction` / `snapshot` / `reset`；
`origin`、`tool_results[].outcome`、`turn`、`harness_fingerprint` 都是旁路观测字段。

最终对整个 history 再调一次 `healDanglingToolCalls`。

### 3.4 healDanglingToolCalls：悬挂工具调用修复

场景：Assistant 发出 ToolCalls，进程在等工具结果时崩溃。
JSONL 里只有 assistant 消息，没有对应 tool 结果。

`healDanglingToolCalls` 检查 history 末尾是否是
`RoleAssistant && len(ToolCalls) > 0`；若是，为每个 ToolCall 伪造一条
`interrupted` 错误的 `RoleTool` 结果，让会话在下次对话时能正常发起请求。

---

## 4. 暂停与恢复

### 4.1 什么是「暂停」

pagent 没有显式暂停命令。暂停 = 进程退出（Ctrl+C、窗口关闭、系统重启）。
只要启动时传了 `-session /path/to/file.jsonl`，退出前的所有事件已同步落盘，
不需要额外操作。

### 4.2 恢复流程（同一 JSONL 路径再次启动）

```
1. OpenSessionStore(path)
     → repairTornTail（修复崩溃尾行）

2. store.LoadEventsWithTurnSeq()
     → bufio.Scanner 逐行解析整份文件；残缺尾行容错忽略，中部损坏行报错
     → 截取到最后一条 snapshot，并扫描全部事件得到最大 turn 序号

3. ReplaySessionEvents(events)
     → 状态机重建 sessionID + history + totalUsage

4. NewSession 检测 len(history) > 0
     → 不写新的 meta 事件（延续旧 session ID）
     → TUI 显示「已恢复 N 条消息」

5. 用户继续输入 → 下一条 user 消息直接 appendMessage 追加
     → LLM 收到完整上下文，对话无缝续接
```

### 4.3 compaction 在恢复中的作用

JSONL 存的是所有原始消息 + compaction 事件，不删旧行。
回放时先把原始消息全部 append，遇到 compaction 事件就按
`DroppedCount + Summary` 原地重建压缩后的 history，
效果与压缩时内存里的状态完全等价。

`Compact()` 成功后还会紧跟一条 `snapshot` 事件，完整序列化压缩后的 history。
`LoadSessionEvents` 读到文件后从**最后一条** snapshot 处截取，只返回
`snapshot + 之后的增量事件`，因此**回放**成本是 O(当前 history) 而不是
O(全部历史)。注意截取发生在解析之后：启动时仍要把整份文件逐行解析一遍，
O(当前 history) 只对 `ReplaySessionEvents` 及其之后的请求体成立，对磁盘解析不成立。
`LoadAllSessionEvents` 不做截取，是库外可用的完整事件入口：
Trace 重建、训练数据导出与后续 `/recompact` 都需要它。

`turn.seq` 在整份文件内全局单调：续跑时 `NewSession` 用
`LoadEventsWithTurnSeq` 扫描**全部**事件（跨 snapshot）取最大序号再接着递增，
`Reset()` 也不清零，因此同一份 JSONL 里不会出现重复序号。

| JSONL 文件内容 | 回放后内存 history |
|--------------|-------------------|
| msg #0…#N（原始） | — 被 compaction 切掉 |
| compaction {DroppedCount=N, Summary="..."} | [User: summary] + [Assistant: ack] |
| msg #N+1…（新消息） | 原样保留 |

---

## 5. 已知限制与待改进项（见 TODO.md P4.5）

| 问题 | 影响 | 计划改法 |
|------|------|---------|
| ~~每次启动重放全部历史~~ | ~~长期会话启动慢，O(全部历史)~~ | 已完成：snapshot event + `LoadSessionEvents` 截取（回放阶段 O(当前 history)，磁盘解析仍是整份文件） |
| ~~keepRecent=4 过于激进~~ | ~~只保留 1 个完整 turn~~ | 已完成：默认提升到 8 |
| summary 是单点失败 | LLM 摘要漏掉关键约定则永久丢失 | /recompact 命令：从原始事件重跑摘要 |
| JSONL 无限增长 | 长期活跃会话文件持续变大 | snapshot 后把旧事件归档到 `<session>.<n>.jsonl` |
