# pagent RSI（L1 → L2）技术架构与工程设计文档（v2 评审收敛版）

> 本文基于对 Google Research 开源仓库 **`google-research/rrsi`**（`arXiv:2609.24972`）的逐模块源码拆读，融合 **SIM / CRSI**（`arXiv:2611.18856`）与 **GUARD**（`arXiv:2611.23476`），并已通过 **Antigravity × Claude 对照 `pagent` 真实源码的深度架构 Peer Review** 收敛修订。
>
> 目标：为 `pagent` 构建一套**可安全演进至 L2（Prompt + 配置 + Skills + Go 钩子代码）**的正则化递归自我改进系统，同时原生沉淀可用于 **未来小模型（如 Qwen4-35B）SFT / Context Distillation / Step-DPO / RLVR** 的高质量轨迹资产。

---

## 当前路线 · 少让用户重复指导

衡量进步的第一件事是下一次真实排障，用户只描述症状，Agent 能否自己找到证据，验证原因，少走上次的弯路。跟踪用户重复指导、从症状到第一条有效证据的时间、无效尝试、误用和成本。通过测试或读过 Skill 都不能单独证明经验有用。

1. **执行**。根据问题和当前项目提供相关经验，允许调查得到新线索后再检索。模型自主决定如何查证，当前任务的事实优先。
2. **学习**。手动 `/learn` 和程序触发的 RSI 复盘共用提炼、合并、预览、确认和热更新。优先在上下文仍完整时从原会话分支；另保留独立提炼，用于换视角复核、整理旧材料。让模型决定新增、修订或跳过。
3. **持续改进**。记录经验实际帮助过哪些调查、在哪些条件下失效。积累反馈后再改进提炼和检索方式。现有评测、隔离和回放用于复查真实问题，避免用合成题分数替代日常收益。

当前已经支持[从本地策展标签导出 SFT 与 Step-DPO](RSI_EXPORT.md)。原始会话只读，打标与导出均无需模型调用。

### M4 长期经验演化

沿用 Skill 作为审阅与回滚单位。每轮复盘都应先考虑已有知识，允许只整理、不新增。

- **[M4a 两级经验与整份复盘](M4a.md)**。一级保留可迁移的方法、适用条件和反例。二级精选少量有鉴别价值的案例，按线索读取。让模型通读目标 Skill 后提出重排、压缩和淘汰建议。
- **[M4b 整册归纳与独立复核](M4b.md)**。通读整份手册，跨经历提炼共用方法，重写具体决策步骤，单独提取案例。用独立上下文检查遗漏，修订后复核。
- **[M4c 基于证据的自我复核](M4c.md)**。固定任务范围，按原始观察复核草稿，复盘有证据支持的失误。
- **[M4d 方法筛选与持续修正](M4d.md)**。区分操作匹配、结果引用与复盘证据。跨版本保留未变方法的反馈，有反例时定向复盘。同一系列内的重复使用只支持该适用范围，跨系列迁移还需独立验证。
- **[M4e 通用化与架构精简](M4e.md)**。由模型选择方法和判断经验价值。程序提供执行环境、可核对的证据与版本管理。隔离专项评测和项目细节，减少重复复核。
- **[M4f 任务复盘与多份提案](M4f.md)**。先按目标和成功标准提炼方法，再决定经验归属。逐份核验、独立查漏、分开确认。
- **[M4g 统一个人经验库](M4g.md)**。统一发现个人共享经验和当前工作区私有经验。跨工作区使用同一份已授权的 Skill 与版本历史，保留独立的反馈和审阅边界。
- **[M4h 项目 Skill 来源与合并](M4h.md)**。项目原件与个人经验统一发现，记录衍生版本和上游基线。由模型进行三方合并，按差异确认。后续继续做跨 Skill 的拆分、归属和去重。
- **[M4i 检索、决策证据与跨 Skill 整理](M4i.md)**。区分目录可见、推荐、读取、引用与效果推断。由模型决定复用、修订、保留案例或独立成册。用真实任务继续验证迁移、重复错误与用户指导的变化。
- **[M4j 主动整理建议](M4j.md)**。手动和自动学习在选择经验归属时顺便比较相关手册。模型判断重复、冲突和过度细分，引用已读版本提出合并、修订或归档。建议独立于任务候选，先看前后对比，再按需生成差异并确认。
- **[M5 持续自我纠错与经验进化](M5.md)**。执行中核对目标，跨压缩保留工作与反证。复盘时单独检查后续观察是否支持旧方法，再用独立任务检验重复错误和用户指导是否减少。

### 实施顺序

- **M3g 会话学习**。沿用模型与思考配置，尽量保持系统提示、工具顺序和消息前缀。学习分支不执行工具，不进入主对话。按证据选择时机，自动生成候选和授权写入分开处理。按服务端回执单独核算缓存读写与新增输出。让同一份经验在本轮保存后、下一次会话中都可用。
- **[M3h 经验迭代](M3h.md) 已接入**。手动学习与自动复盘共用逐条增量合并。保留未涉及的旧知识，按适用范围区分例外和纠错。核对引证并记录版本，冲突未解决时不写入。个人经验支持停用和回滚，写入仍需确认。
- **[M3i 日常反馈](M3i.md) 已接入**。按工作区、经验版本和日期记录推荐、读取、引用、验证和重复指导信号。用户反馈调整后续推荐，有新证据时定向复盘。持续观察同类任务的误用、重复指导、工具调用与成本变化，长期收益待验证。
- **[M3j 轨迹复核](M3j.md) 已接入**。在当前上下文的一次学习请求中同时复核经验效果。按实际可见的规则、后续操作、工具结果与结论核验，分开记录显式引用、轨迹推断和人工反馈。
- **M4 迁移**。跨项目只带可迁移的方法，项目内部标识留在原作用域。更换配置中的模型后验证同一方法是否仍然有用。

### 早期实验与可复用设施

- **M3e 经验价值**。在 VibeMemBench 的 Go 子集上，用同一解题器对比无经验、事先核实的参考经验和自动提取经验。以可执行测试判定，配对报告通过率、工具调用和 Token，额外核算提炼成本。区分人工核验、执行核验及模型审阅。[两题试跑](../eval/experiments/m3e/pilot.md) 仅观察到自动组少用工具，暂无通过率增益。
- **M3f 提炼质量**。从成功与失败的工具轨迹抽取事实、办法和反例，记录可追溯的证据。先直接提供相关经验，隔离提炼与检索的影响。[首条三项目序列](../eval/experiments/m3f/README.md) 在共同留出题上三组均未通过，需分开核对证据获取、引用与判断。[增量修订序列](../eval/experiments/m3f-delta/README.md) 拒绝错误反例，逐条保留旧规则并复查旧判断。留出题的模型仍未正确应用规则，暂不晋升。[逐项复核与输出额度对照](../eval/experiments/m3f-apply/README.md) 记录证据、规则适用性、逐列检查与结论一致性。本次无截断，尚未取得迁移收益。
  [八轮连续学习与自主记忆诊断](../eval/experiments/m3f-loop/README.md) 中，四题留出两组都全过。单独给 pagent 问题和通过标准，它自主修复并验证，未主动记录。另以保存经验为目标时工具写入成功。下一步区分何时触发复盘、经验能否通过核验和后续任务是否受益。
[跨项目连续学习题单](../eval/experiments/m3e/series.md) 追踪同一条方法的版本。A 完成后提炼 v1，在 B 上用结果与反例修订为 v2。C 留出并对比无经验、v1、v2，分别测量首次迁移和修订收益。把关键证据出现的步骤、重复操作与误用一起记录。经验允许保持、收窄或退役。

保留 M3a–d 的审计、成本与隔离设施。单条复核提示的演化仅作为专项诊断。以下为前期架构和实现记录。

## 0. v1 → v2 架构评审收敛摘要

对照 `loop.go`、`compact.go`、`output_guard.go`、`path_guard.go`、`provider.go`、`skill.go` 逐行核查后，v2 修订了 6 个核心决策：

| 争议 / 风险点 | v1 缺陷 | v2 收敛决策 |
| --- | --- | --- |
| **L2 钩子数量与耦合** | 正文写 5 个、代码列 6 个；`BeforeCompact` 暴露裸历史；`BeforeTurn` 重叠且威胁 Prefix Cache | 收敛为 **4 个正交生命周期钩子 + 1 个静态只读注册器**；严禁触碰 SystemPrompt/Tools/CallID/切分点；统一 `recover()` + `1s` 超时 + 并发安全 |
| **PostProcess 与 OutputGuard 顺序** | 未定义前后顺序，可能污染 artifact 或丢失 `artifact_id` | 内核先将**原始输出落盘 artifact**（保真），再调钩子生成展示文本，并强校验 `artifact_id` 保留 + 最终长度二次硬截断 |
| **Go L2 自改代码安全** | 仅靠 `go vet` + LLM Critic 无法防 `os`/`net`/`unsafe`/全局状态/删改单测 | 新增确定性 **`rsi lint`（`go/ast` 静态红线）**：导入白名单、禁包级 `var`/`init`/`go`、门测试外置到不可写 `gatetests/`、护栏参数内核 `min` 钳制 |
| **小样本数学退化** | 照搬 178-trial 尺度（`beta1=40`、`w_c=15`、`delta=0.05`）在 20-trial 下系统性失真 | 样本调整为 **6–8 Train × `k=3`**；$\delta$ 用二项模型 + `1.5*quantum` 下限；$\beta_1$ 按量子翻转数重参数化；成本改用 `WeightedUnits`；每 3 轮重测 incumbent 防 $S^*$ 棘轮虚高；区分 infra 故障与代码崩溃 |
| **后训练数据反哺** | 未在 M1 明确 Trace 字段，后期导出 SFT/DPO 会缺关键信号 | M1 直接锁定 **8 项 Trace Schema**（含 `origin` 合成/压缩打标、四分量 Usage、审批/护栏拦截事件、可保留的原始 artifact、采样温度记录） |
| **M2 / M3 范围过大** | M2 塞入易泄漏的 `memory`/`subcall`；M3 混写纯函数与 LLM 编排 | `memory`/`subcall` 延后至 M3 之后；M3 拆为 **M3a（纯函数引擎+单测）** 与 **M3b（LLM 驱动环路）** |

---

## 1. 设计总纲与核心原则

传统 Agent 自进化失败的根因只有三个：
1. **自适应过拟合（Adaptive Overfitting）**：针对评测题写特化分支、记答案、刷高分但泛化归零；
2. **噪声追逐与复杂度膨胀（Noise Chasing & Bloat）**：评测存在随机波动，每轮往 Harness 里堆补丁，Token 暴涨、旧补丁沦为负资产；
3. **无隔离自毁（Unbounded Self-Damage）**：L2 改代码时破坏编译、死循环、删改单测或绕过安全红线。

本设计的核心工程原则：
- **架构解耦**：演化编排器独立在 `cmd/rsi` + `internal/rsi`，绝不侵入 `pagent` 主循环；
- **硬隔离（L2 核心前提）**：把 `pagent` 严格切分为 **不可变内核（Frozen Core）**、**不可写门控测试（Gate Tests）** 与 **可进化表面（Evolvable Surface）**；
- **确定性防线优先于 LLM 审查**：Go AST 静态白名单（`rsi lint`）+ 内核护栏钳制 + 独立 `gatetests/` 守底线，LLM Critic 专攻语义泄漏与作弊动机；
- **Git Worktree 隔离**：候选改动在独立 branch/worktree 中起草、审查、编译、冒烟、评测，胜出才 fast-forward `evolve/<domain>`，**绝不触碰 `main`，绝不自动 `git push`**。

---

## 2. `google-research/rrsi` 源码精读拆解

以下核心机制直接提炼自 `google-research/rrsi`（`rrsi/*.py`、`domains/coding/*`、`third_party/harbor_terminus2/mechanisms.py`）：

### 2.1 源码模块映射全景

| 模块 | 核心职责 | 吸收进 `pagent` 的关键设计 |
| --- | --- | --- |
| `rrsi/loop.py` | 完整演化环路（Algorithm 1 + 2） | 全阶段落盘 JSON 断点可续跑；零重跑 `readjudicate` 与故障重测 `reevaluate` |
| `rrsi/analyst.py` + `digester.py` | 三视角轨迹分析 `Analyze(H_t, D)` | Batch Analyst 绝不读原始轨迹；并发派发只读 Digester（`<6000` 字符）；跨轮稳定模式命名；显式维护 `success_habits` 防退化 |
| `rrsi/schedule.py` | 余弦退火编辑预算 $b_t$ | $b_t = \lceil b_{\min} + \frac{b_{\max}-b_{\min}}{2}(1 + \cos\frac{\pi t}{T}) \rceil$，早期协同探索，后期退火到 1 实现精准归因 |
| `rrsi/components.py` | 9 维组件词表 $K$ 与 diff 重打标 | 校验 Proposer 声明的 `component` 是否有真实 diff 证据，防改标签骗取探索槽或新颖度加分 |
| `rrsi/history.py` | 历史账本 $L_t$、停滞检测 $\sigma_t$、剪枝集 $B_t$ | 每条 edit 一行 JSONL；追踪未试组件 $U_t$ 和近窗无收益组件 $B_t$（引导主动删减失效机制） |
| `rrsi/propose.py` | 正则化提议 Agent | 路径沙箱；**禁止 Abort**；强制 `predicted_affected` + 三段式反事实检验（`corrective`/`preservative`/`transfer`）+ 归因记分板 |
| `rrsi/critic.py` | 评测前双层泄漏审查 + 有界修复 | 正则预检（含密钥、评测器路径、所有 `task_id`）+ 6 条语义红线 + `repair_rounds` 原地修复；禁止 Critic 猜语法错误 |
| `rrsi/evaluate.py` + `calibrate.py` | 指标聚合与噪声带 $\delta$ 标定 | 缺失/崩溃 trial 按 `0.0` 计入全分母；重复基线 / Bootstrap 标定 $\delta$ |
| `rrsi/selection.py` | 稳定性感知接收与成本规则 | 噪声地板 $S^* - \delta$ + 分段成本/新颖度判据 + 不可补偿领域守卫（`Domain.guards`） |
| `rrsi/gitops.py` | Worktree 沙箱与树哈希校验 | `evolve/<domain>` 演进链；用 `git rev-parse <ref>:<path>` 锁定不可写文件树哈希 |

---

## 3. `pagent` L2 RSI 总体架构设计

### 3.1 目录边界：不可变内核 vs 可进化表面（L1 + L2）

```text
02-agent/pagent/
├── harness/                        # 【L1 可进化表面 — 配置与文案】（M0 落地）
│   ├── embed.go                    #   [冻结] 只读桥接，Proposer 不可改（树哈希校验）
│   ├── system_prompt.md            #   [prompt] 主系统提示词
│   ├── config.json                 #   [config] 策略参数（内核对其护栏字段强制 min 钳制）
│   └── skills/*/SKILL.md           #   [skill]  可进化技能包（配只读 read_skill 工具）
│
├── internal/harness/
│   ├── harness.go                  #   [冻结] 加载、校验、指纹与内核上限钳制
│   ├── substrate/                  #   [冻结] 惰性基座
│   │   ├── read_skill.go           #     [M2] 只读技能披露工具（复用 path_guard 安全边界）
│   │   ├── memory.go               #     [M3 之后] 实体无关过程记忆（强制 trial 级命名空间 + 结束驱逐）
│   │   └── subcall.go              #     [M3 之后] 有界单次政策子调用（独立预算 + 统一成本记账）
│   ├── gatetests/                  #   [冻结] 外置冒烟守门测试（Proposer 不可读写！）
│   │   └── gate_test.go            #     测 panic 隔离、1s 超时、并发 -race、bounce 上限、Prefix Cache 不变性
│   └── hooks/                      # 【L2 可进化表面 — Go 钩子代码】（M2 落地）
│       ├── contract.go             #   [冻结] 接口契约（Proposer 不可改，树哈希校验）
│       ├── pipeline.go             #   [可写] NewPipeline() 装配入口
│       └── *.go                    #   [可写] Proposer 新增/修改的机制模块（禁改删既有 *_test.go）
│
├── internal/agent/                 # 【永久冻结内核】loop.go 薄挂载 hooks；approval.go 红线永冻
├── internal/tool/path_guard.go     # 【永久冻结内核】工作区沙箱永冻
├── internal/provider/              # 【永久冻结内核】SDK、鉴权与 Prefix Cache 契约永冻
│
├── eval/                           # 【评测集 — Proposer 沙箱外】
│   ├── rrsi.json                   #   小样本校准后的超参数配置
│   ├── tasks/                      #   Train（6-8 条 × k=3，仅以渲染轨迹形式间接暴露）
│   ├── fixtures/                   #   任务初始工作区快照（每 trial 拷贝至独立临时目录）
│   └── heldout/                    #   Hold-out（5-6 条 × k=3；Proposer/Analyst/Critic 均不可见）
│
├── internal/rsi/ & cmd/rsi/        # 【永久冻结编排器】含 rsi lint (go/ast) 静态守卫
└── runs/<domain>/                  # 【运行态 — gitignored，全阶段 JSON 断点可续跑】
```

### 3.2 L2 Go 钩子契约（`internal/harness/hooks/contract.go`，4 钩子 + 1 注册器）

`contract.go` 冻结不可修改，严格对齐 `pagent` 现有内核不变量（`CallID` 强配对、`RoleUser` 压缩切分、Prefix Cache 字节级稳定、`OutputGuard` 原始落盘保真）：

```go
package hooks

// Pipeline 由 internal/harness/hooks/pipeline.go 的 NewPipeline() 装配。
// 内核硬保障：
//  1. 每次钩子调用均包裹 defer recover() 与 context.WithTimeout(ctx, 1*time.Second)，异常或超时降级为 no-op 并记录 trace 事件。
//  2. 所有方法可能被并发调用（尤其是 PostProcessToolOutput 处于 ExecuteParallel 路径），禁止无锁共享可变状态。
type Pipeline interface {
    // 1. [prompt / control_flow] 每次模型调用前触发（TurnStart=true 表示本轮首次调用，替代原 BeforeTurn）。
    //    - 仅传入只读快照；严禁修改 SystemPrompt 与 Tools 声明（保护 Prefix Cache）。
    //    - 仅允许返回尾部追加指令（AppendUserNotes），由内核以 origin:"hook" 合成消息追加至历史尾部。
    BeforeModelCall(ctx context.Context, in ModelCallView) ModelCallAdvice

    // 2. [output_plumbing] 纯内容变换：内核已先将原始工具输出 raw 落盘为 ArtifactID（若超阈值），
    //    此处仅允许加工展示给模型的文本；严禁增删工具结果、改动顺序、修改 CallID 或 IsError。
    //    - 返回空串等同 no-op。
    //    - 若 in.ArtifactID != "" 且返回值丢失该 ArtifactID，内核自动回退默认预览。
    //    - 若返回值仍超过 OutputGuard 硬上限，内核执行二次安全头尾截断。
    PostProcessToolOutput(ctx context.Context, in ToolOutputView) string

    // 3. [context_mgmt] 指令式压缩建议，不暴露裸 []provider.Message（findSafeSplitIndex 始终归内核）：
    //    - SummaryDirectives：追加到 compactionSystemPrompt 的“必保事实”清单。
    //    - ProtectRecentTurns：仅允许按“完整 Turn 块”粒度扩大保留窗口（不可缩小低于下限）。
    BeforeCompact(ctx context.Context, in CompactView) CompactAdvice

    // 4. [control_flow] 正常收尾前的有界核验门：
    //    - 拥有独立 bounce 计数器（内核硬顶 <= 2，不挤占 MaxContinuations）。
    //    - 在 finishWithoutTools（护栏熔断没收工具）路径上【绝不触发】。
    //    - BouncePrompt 非空时内核以 origin:"hook" 追加提示继续迭代；空串则放行。
    BeforeComplete(ctx context.Context, in CompleteView) CompleteAdvice

    // 5. [client_tool] 仅在 Session 构造期调用一次的静态扩展工具注册器（M2 先交付接口与 Noop，真实工具 M3 启用）：
    //    - 不传递 rootDir（防绕过 path_guard）。
    //    - 内核强制工具名前缀 xt_、禁止覆盖内置工具、按名稳定排序注册（保护 Prefix Cache）、
    //      且一律自动再包裹 WrapWithOutputGuard 与审批门。
    RegisterExtraTools(reg ToolRegistrar)
}
```

### 3.3 Go L2 确定性静态守卫：`rsi lint`（`internal/rsi/lint.go`）

在 LLM Critic 之前增加确定性 `go/ast` + `go/parser` 检查门，直接封死 Go 语言特有的 L2 越界风险：

1. **导入白名单（硬红线）**：
   - **严禁**：`os`、`os/exec`、`net`、`net/http`、`syscall`、`unsafe`、`reflect`、`runtime/debug`、`io/fs`、`//go:linkname`、`import "C"`；
   - **严禁**：`internal/agent`、`internal/rsi`、`cmd/*`（杜绝循环依赖与篡改 `Session`/审批门）；
   - **允许**：纯计算/文本标准库（`strings`、`strconv`、`regexp`、`sort`、`slices`、`maps`、`context`、`time`、`encoding/json`、`unicode/utf8`、`fmt`、`errors`、`math`、`bytes`、`crypto/sha256`、`encoding/hex`）以及只读类型/基座包（`internal/harness/hooks`、`internal/harness/substrate`、`internal/provider` 仅类型、`internal/tool` 仅类型）。
2. **禁包级 `var` 与 `func init()`**：所有状态必须通过 `NewPipeline()` 实例化在 struct 内部，彻底消灭全局状态篡改和跨 trial 隐蔽内存泄漏。
3. **禁 `go ` 语句与裸 `time.Sleep`**：防止 goroutine 泄漏和 eval 进程悬挂（`-race` 抓不到泄漏）。
4. **禁改删既有测试与冻结文件**：`gitops` 树哈希锁定 `harness/embed.go`、`internal/harness/hooks/contract.go`、`go.mod`、`go.sum`、`go.work`、`internal/harness/gatetests/`；diff 规则禁止修改/删除任何已有 `*_test.go`。
5. **护栏参数内核钳制（M2 实施）**：评测 Runner 启动候选二进制时显式通过 CLI flag 施加硬顶（`-max-steps` / `-budget` / `-max-repeat`），并在 **M2** 为 `internal/harness` 补齐对 `config.json` 护栏/输出上限的 `min(config, kernelCap)` 钳制（M0 仅含正数下界校验）；Critic DEGENERATE 规则额外拒收放宽护栏方向的 diff。

---

## 4. 适配小样本的 RRSI + GUARD + SIM 数学与筛选规范

针对个人实验的真实小样本尺度（**`6–8` 条 Train × `k=3` trials = `18–24` trials**，单次 trial 翻转量子 $q = \frac{1}{k|D|} \approx 0.042\text{–}0.056$），对原版 178-trial 参数作如下显式重标定：

### 4.1 噪声带 $\delta$ 标定（区分题内采样方差 vs 跨题泛化方差）
- **固定 `evolve` 集上的题内采样噪声**（对齐 `google-research/rrsi/rrsi/calibrate.py:55`）：由于同一道题的 $k=3$ 次 rollout 共享题目难度（题间异质、题内条件独立），必须采用 **Within-task Trial Bootstrap**（在每道题内部对 $k$ 次 trial 有放回重采样 2000 次，计算 $\text{sd}_{\text{null}} = \sqrt{2}\cdot \text{se}_{\text{within}}$），并与量子下限取大值：
  $$\delta = \max\!\left(z \cdot \text{sd}_{\text{null,within}},\; 1.5 \cdot q\right), \quad q = \frac{1}{k|D|},\; z = 1.65\text{–}2.0$$
- **统计边界显式声明**：`within-task bootstrap` + $1.5q$ 下限确保 **至少净翻转 2 个 trial（$\ge 2q$）才跨入真实增益区**，但它**只防同题采样抖动，挡不住 6–8 题规模下的题目特异性过拟合**；后者由 Critic 语义防泄漏 + Hold-out 审计承担，绝不混为一谈（也不在 6–8 题上对 Selection 使用会把 $\delta$ 拉爆到 `0.30+` 的 task-cluster bootstrap）。
- **采样可控性**：在 M1a 给 `provider.TurnRequest` 补充可选 `Temperature *float64`（注：`internal/provider/` 仅对 **RSI Proposer 永久冻结**，人类在 M1a 前可做此一次性接口扩展），评测期固定低温或显式记录。

### 4.2 成本与新颖度规则（按翻转量子重参数化 + `WeightedUnits`）
- 成本指标 $C$ 改用 `pagent` 现成的 `provider.NormalizedUsage.WeightedUnits()` 均值（已按 `CacheRead × 0.2` 加权，消除缓存波动导致的原始 Token 噪声）。
- **噪声调整地板**：$S' \ge S^* - \delta$。为防止小样本 $S^*$ 棘轮效应虚高，**每 3 轮对 incumbent 重测一次并刷新 $S^*$**。
- **真实增益区**（$\Delta S > \delta$）：按净翻转数重参数化：
  $$\Delta C \le \beta_0 + \beta'_1 \cdot \frac{\Delta S}{q}, \quad \beta_0 = 0.10,\; \beta'_1 = 0.10$$
  （免费容忍 10% 成本波动，每净多通过 1 个 trial 允许多花 10% 加权成本；降成本恒通过）。
- **噪声带内**（$\Delta S \le \delta$）：
  $$w_s \Delta S - w_c \Delta C + w_n \nu(l') > 0, \quad w_s = 0.0,\; w_c = 5.0,\; w_n = 0.5$$
  首次引入合法 $K_{\text{str}}$ 结构原语时，上式要求 $\Delta C < 10\%$。正好增加 10% 时效用为零。普通改动在噪声带内需要降本。
- **停滞探索槽**：$w = 3$，且仅当 $U_t \neq \emptyset$ 且 $t \le \lfloor 2T/3 \rfloor$ 时占 1 个槽位。

### 4.3 GUARD 双层 Grader 与 trial 级 Soft-HURT 守卫
1. **双层 Grader**：优先确定性校验（`go test`/退出码/文件断言）；无标准答案任务使用原子 `checklist` + 原生 `TurnRequest.JSONSchema` 逐项打分。
2. **区分 Infra 故障 vs 代码缺陷**：
   - 明确归类为基础设施异常（API 429/5xx、网络断连）的 trial 在当轮候选与 incumbent 的配对比较中按 **complete-case 同步剔除**（超出 `invalid_missing_frac` 则整轮标 `eval_invalid` 重跑）；
   - 候选自身引发的编译/panic/超时/工具异常**绝不视为 infra 故障**，按 `0.0` 计入全分母。
3. **Soft-HURT 定向后悔门控**（挂入 `Domain.guards`，按任务配对 / trial 级计算）：
   - 仅当 $\sum \text{hurt} - \lambda_{\text{hurt}} \sum \text{gain} \ge q$（严格不等式 + 1 个量子缓冲，$\lambda_{\text{hurt}} = 0.5$）时拒绝；
   - 标记 `critical: true` 的核心基线任务，下降 $\ge 2/3$（`k=3` 下至少退化 2 个 trial）一票否决，单 trial 抖动只记账不误杀。

### 4.4 Hold-out 审计与 SIM 跨模型重验
- **Hold-out 统计功效声明**：`5–6` 题 × `k=3`（15–18 trials）只能审计**大效应（约 ±0.15–0.20 级别）**，检不出微弱退化；绝不用 Hold-out 结果反向调参，仅用于最终泛化健康度体检。
- **SIM 账本**（`runs/<domain>/sim_memory.jsonl`）：记录 `problem_cluster`、`policy_model`、`harness_commit`、`component`、`hypothesis`、`diff_ref`、`predicted_affected/hit`、`unpredicted_regressions`、`delta_S`、`delta_C`、`accepted`、`revalidations[]`。切新模型执行 `rsi revalidate --policy <spec>` 时，自动对比 $H_0$ 与 incumbent 并对历史已合入改动做消融重验，负收益规则自动送入剪枝集 $B_t$。

---

## 5. M1 Trace Schema（同时服务 Digester、SIM 与未来小模型后训练反哺）

核心判据：**能否字节级重建“模型当时看到的世界”，并干净区分真实交互与脚手架干预**（为未来 Qwen4-35B 的 SFT / Context Distillation / Step-DPO / GRPO 零返工铺路）。

每条 trial 落盘一份结构化 Trace JSONL（复用 `provider.Message` 序列化），必须包含以下 8 类字段：

1. **逐 Step 全量输入/输出**：每步 `TurnRequest` 侧（有序工具名列表、thinking 档位、max_tokens、temperature、DisableToolUse/WebSearch）与 `TurnResponse` 侧（stop_reason、原始 `ToolCall.Arguments` 原文、逐条 `ToolResult` 的 `CallID/IsError/Content`）。
2. **“模型所见”与“原始保真”双轨存储**：Trace 记录经 `OutputGuard` + Hook 处理后的模型可见预览及 `artifact_id`；`ArtifactStore` 为 eval 模式提供 `KeepOnClose` 开关，完整保留原始工具输出供 Digester 排查与训练校验。
3. **消息来源打标（`origin`，防脚手架污染）**：
   - `"user"`：真实用户 / 任务指令；
   - `"synthetic"`：内核 `continuationPrompt` 注入消息（熔断收尾提示词改为瞬态附加在收尾请求末尾，不写入 history/JSONL，并配 DSML 过滤与纯文本总结重试，避免污染后续轮次）；
   - `"hook"`：L2 `BeforeModelCall` / `BeforeComplete` 注入指令；
   - `"compaction"`：`Compact()` 生成的 `[Conversation Summary]` 摘要对。
   > 导出 SFT / Context Distillation 集时可一键剥离或筛选，绝不与真实对话混淆。
4. **最终答案双层记录与终态标志**：同时存拼装后 `Answer` 与逐 step 原文，保留 `Truncated`、`StoppedByGuard`、`StopReason`（`StoppedByGuard=true` 的降级总结在 SFT 正样本中强制剔除）。
5. **逐 Step `NormalizedUsage` 五分量**：`UncachedInput`、`CacheRead`、`CacheWrite`、`Output`、`Reasoning` + `WeightedUnits` 原样落盘。
6. **审批与护栏事件流**：`tool_denied`（含用户拒绝理由，直接产出 Step-DPO 黄金对）、`tool_blocked`（LoopGuard 指纹拦截）、`guard_stop`、`hook_timeout/panic`、`auto_continuation` 次数。
7. **环境与配置指纹**：`schema_version`、`harness_commit`、`harness_fingerprint`（复用 `provider.HashSystemPrompt` 风格）、`policy_provider/model/temperature`、`fixture_hash`、`task_id`、`trial_idx`、`compacted` 标志。
8. **裁判与有效性明细**：确定性命令与退出码、GUARD checklist 逐项 `pass/fail/evidence`、`validity`（`ok` / `infra_failure` / `agent_timeout` / `agent_error`）。

---

## 6. 分阶段实施路线图（M0 → M1 → M2 → M3a → M3b → M3c → M4 → M5）

| 里程碑 | 核心产出 | 验收门槛 |
| --- | --- | --- |
| **M0（已完成）** | **L1 版本化 Harness 外置 + `/learn` 与 `read_skill`**：`harness/{system_prompt.md,config.json,embed.go}`、`internal/harness/`、`internal/learn/`、`internal/tool/read_skill.go`、`cmd/cli` `-harness`/`-learn-dir` 与 `/learn` 确认卡片 | `go test -race ./...` 全绿；禁 CWD 自动探测；未知字段与非法配置 Fail-Closed；个人 Skill 物理隔离在 `~/.config/pagent/skills/` |
| **M1a（1 天）** | **Trace 旁路 Schema + Runner 引擎**：<br>• `provider.TurnRequest` 补可选 `Temperature *float64`、`ArtifactStore` 补 `KeepOnClose`<br>• 旁路 `origin` / `origin_subtype` 事件信封（不改动 `provider.Message` wire 结构）<br>• `internal/rsi/{task,trace,runner,grader,evaluate,calibrate}.go` + `cmd/rsi {eval,smoke,baseline,calibrate}` | 完整落盘第 5 节 8 类 Trace 字段；`rsi smoke --assert-fixture-unchanged` 与 within-task bootstrap 标定单测全绿 |
| **M1b（1–1.5 天）** | **真实 Trace 聚类 + 失败模式任务集与基线标定**：<br>• 对真实历史会话聚类出 Top 3 失败模式<br>• 编写 `eval/tasks/`（**6–8 Train × `k=3`**）+ `eval/heldout/`（**5–6 Hold-out × `k=3`**，含 2–3 条无工具纯推理哨兵）+ 独立 fixtures + 确定性 grader | 用配置中的策略模型并发跑通 `baseline` 与 `calibrate`；固定模型和思考档位，重复测量基线波动，目标通过率为 **25%–75%** |
| **M2（1 天）** | **L2 最小钩子内核 + Go AST 守卫**：<br>• `internal/harness/hooks/{contract.go,pipeline.go}`（4 钩子 + `ToolRegistrar` + `NoopPipeline`）<br>• `internal/harness/substrate/read_skill.go`（只读技能披露，经 `path_guard`）<br>• `internal/harness/gatetests/`（外置不可写门控测试：panic/1s 超时/并发 `-race`/bounce 上限/Prefix Cache 不变性）<br>• `internal/rsi/lint.go`（`go/ast` 白名单与禁 `var`/`init`/`go`）+ 内核护栏 `min` 钳制<br>• *（`memory.go` 与 `subcall.go` 明确延后至 M3 稳定后）* | 默认 `NoopPipeline` 行为零回归；`rsi lint` 单测覆盖全部 7 条红线；`gatetests` 在 `-race` 下全绿 |
| [**M3a 实现与验证**](M3a.md) | **RRSI + SIM + Soft-HURT 纯函数内核**，含 `internal/rsi/{gitops,components,schedule,history,sim,selection}.go`、`cmd/rsi {status,readjudicate,reevaluate}` 和每 3 轮 incumbent 重测节奏 | 100% 无网络确定性单测覆盖（退火预算、diff 重打标、小样本 $\delta$/$\beta'_1$/`WeightedUnits`/Soft-HURT、Worktree 快进与树哈希校验） |
| [**M3b 复测未通过**](M3-acceptance.md) | 分析、提案、Critic、隔离评测和筛选。第 8–10 轮验证单条经验、选择性调用和组合。后续[非格式纠错诊断](M3b-outcomes.md)比较静态经验和可定位的冲突证据。[双批复测](M3b-stability.md)独立审计同类与通用任务，强制收尾保留成本并否决稳定性。后续[二次校验](M3b-final-check.md)对显式状态查询验证最终集合，并限制缺页读取。[开发任务复核](M3b-dev-check.md)用独立测试和改动顺序核对修复结果 | 候选反复测量仍有收益，且通过静态检查、门控测试、筛选和独立留出审计 |
| [**M3c**](M3c.md) | 经验管理与持续学习。[第三版通过独立验证](M3-acceptance.md)。记录来源、适用条件、反例、验证记录、版本和状态 | 从真实失败和成功恢复中提炼草稿，经验证和确认后启用。可合并、停用、回滚和追溯 |
| [**M3d 连续进化**](M3d.md) | 20 轮自动提案、配对筛选与版本传递，按包隔离两批留出，再用历史补丁检查跨任务迁移 | 流程跑通，稳定收益未通过。冻结经验没有提高独立纠错率，保持关闭 |
| **M3e–j 经验学习** | [当前路线](#当前路线--让历史经验进入下一次决策) | 分开验证经验价值、提炼质量、检索、失效和长期收益 |
| **M4** | SIM 跨配置重验及 SFT、DPO 样本导出 | 切换配置后重新消融，保留既有证据。按来源排除脚手架、泄漏、异常和未验证答案。完成小规模数据验收 |
| [**M5**](M5.md) | 过程纠错、工作记忆、经验修订和长期验证 | 比较纠错延迟、重复探索、误改、用户重复指导与额外用量 |
| 后续训练 | 专属模型训练和持续演化 | 在独立留出任务上相对基座验证收益，检查通用能力回退，并重新验证已有经验 |

### 从第 8 轮开始

1. 先重查本地真实会话。分开记录工具失败、用户纠正、最终失败和已验证的恢复。真实内容仅供本地分析，开发评测使用独立编写的代码、测试和答案。
2. **R8 单条经验与自我纠错**。将候选压缩为一条可执行的检查。分别比较不复核、通用复核和一条针对性复核。保存同一首稿的判分，复核不得访问评分器、标准答案或其他组结果。分别报告错转对、对转错、维持正确、未修复、额外 Token 和每次通过的成本。首稿与复核在一次任务内完成，限制复核次数，避免反复改写。
3. **R9 条件选择**。只用当前请求、首稿和执行证据决定是否复核。对比固定加载和按需加载，单列未命中和误触发的影响。不得用任务编号、参考答案或模型名路由。[实测报告](M3b-round-9.md) 分开记录预先冻结的版本和修正后的离线重放。
4. **R10 组合与淘汰**。比较单条与组合的增量收益，对冲突、冗余或反复引入回退的经验降级或停用。[组合评测与筛选](M3b-round-10.md) 保留原始实验记录，生成只含复验候选的独立清单。通过新的独立验证后再进入 M3c 的日常使用流程。

策略、思考档位、导师与预算来自配置。模型与调用参数只进入评测记录。经验描述方法、适用边界与证据，可在更换环境后重新验证。诊断题始终与训练、晋级审计隔离。


---

## 7. 安全与成本硬底线

1. **可写面双锁**：Proposer 工具层路径锁 + `gitops.commit_path` 路径白名单 + `rsi lint` AST 红线 + 冻结文件树哈希四重防护。
2. **分支与远程红线**：全程仅在 `evolve/<domain>` 及 `<domain>/r<t><v>` 推进，绝不触碰 `main`，绝不自动 `git push`；每个胜出轮次打本地 Tag `rsi/<domain>/r<t>`。
3. **成本熔断**：单任务超时（默认 `120s`）、单轮 Token/费用硬上限、演化总轮数 `T` 硬上限（含 `readjudicate`/`reevaluate`/`revalidate` 预算配额）以及 `runs/<domain>/STOP` 哨兵优雅停机。
4. **防评测泄漏**：Hold-out 目录永远不向 Analyst/Digester/Proposer 暴露；全部 `task_id` 与 grader 断言路径自动注入 Critic 正则黑名单。
