# pagent 双飞轮 RSI 蓝图架构总纲（Master Blueprint）

> 本文为 `pagent` 长期自我演进系统的**顶层战略与架构总纲**（由 Antigravity × Claude 经两轮深度对抗评审收敛形成）。
> - **本文回答**：方向怎么选、终局做成什么样、系统怎么分层、哪些是今天必须锁死的不可逆抽象（One-way Doors）、以及如何反哺未来小模型（如 Qwen4-35B）的后训练。
> - **配套详设**：M0–M4 的具体 Go 接口、小样本数学公式、AST 静态守卫与单测验收标准见 [RSI_DESIGN.md](RSI_DESIGN.md)；Google 四篇 RSI 论文笔记见 [RSI_NOTES.md](RSI_NOTES.md)。

---

> **当前实施顺序** 以 [日常学习路线](RSI_DESIGN.md) 为准。日常学习进入 [M4 长期经验演化](M4a.md)，以 Skill 管理方法论，按需回忆典型案例，复盘整份手册，检验能否减少重复指导。下文为长期蓝图，夜间自动改代码、训练模型均未默认开启。

## 1. 核心愿景：双飞轮螺旋上升

我们构建的不是学术刷榜脚本，而是一套运行在**个人 Mac + Colab/单卡 A100** 现实约束下的**双飞轮工程进化系统**：

```text
           ┌──────────────────────────────────────────────────────────┐
           │   飞轮一（Outer Loop · Harness RSI · 零 GPU · 按周演进）    │
           │  日常干活 + /learn 策展 → 夜间 RRSI 提案/剪枝 → 晨间 5 分钟合并  │
           │  产出：更强 Prompt/Skills/L2 钩子 + 高纯度验证轨迹 & DPO 偏好对 │
           └────────────────────────────┬─────────────────────────────┘
                                        │ 沉淀不可变轨迹湖 + 金标 Sidecar
                                        ▼
           ┌──────────────────────────────────────────────────────────┐
           │   飞轮二（Inner Loop · Weights Post-Training · 按季度演进）  │
           │  定向外科手术 LoRA（SFT/去脚手架蒸馏 + Step-DPO + RLVR/GRPO）  │
           │  目标：把外挂脚手架直觉烧录进 35B 专属小模型（如 Qwen4-35B）    │
           └────────────────────────────┬─────────────────────────────┘
                                        │ 换上新权重，触发 SIM Re-validation
                                        ▼
                       自动卸载已内化的旧 Skill/钩子（省 Token）
                       腾出自由度攻克下一代更难工程问题 → 回到飞轮一
```

---

## 2. 战略校准：真护城河 vs 高噪陷阱

在“个人开发者 + 日常真实使用 + 有限算力”前提下，我们从第一性原理做过残酷筛选：

### 2.1 必做的高杠杆支柱（真护城河）

1. **Tier-0 策展入口：`/learn` + Auto-Learn Drafts（一鱼三吃）**
   - 信号质量金字塔从高到低为：**`/learn` 人工策展（Tier-0） > HITL 拒绝与理由（Tier-1） > LoopGuard 拦截（需加 `cause` 分类） >> 连续工具报错 / git 撤回（高噪，须先 triage）**。
   - **手动 `/learn`**：解决完硬核线上 Bug 后顺手执行，直接读取刚完成的轨迹，一次完成三件事：① 提炼/合并结构化排错 SOP 到 `harness/skills/<topic>/SKILL.md`（走极简 Diff 卡片确认）；② 生成 1 条脱敏抽象模式微回归用例存入 `eval/learned/`（学过的永不遗忘）；③ 离线 Sidecar 打上 `curated_positive` 金标（直通后训练矿池，并标记排查弯路 vs 正确分叉为候选 Step-DPO 对）。
   - **自动兜底 Auto-Learn（解决“老忘记”）**：Phase 1 先采用**零额外 Token 的静默记录模式**（只记录候选会话 Delta 信号，不调预检 LLM、不弹 Draft）；攒够 2 周真实会话后人工复盘 Top 会话反推权重与阈值，Phase 2 再开启 `<200 token` 预检 + 后台异步 **Learn Draft**，**永远不静默直接修改 Skill**。
2. **失败模式分类学（Failure Mode Taxonomy）优先于无差别刷分**
   - 不盲目堆大题库：先对日常 Trace 做聚类，抽出 Top 3 高频失败模式（如压缩后丢关键符号、工具参数格式反复错、路径歧义），为每个模式写 2–3 条确定性专项 Train 题，单次改进就能打出 20%–30% 的清晰信号。
3. **`SKILL.md` 蒸馏压缩 = 零 GPU 微型 Context Distillation**
   - 2000–3000 token 的长 SOP 跑过几轮后，按步骤命中率压缩成 400–600 token 精华版，细节下沉为按需 `read_artifact`/参考文件，压缩前后用 eval 验证通过率不降——**今天到 M2 就能零 GPU 落地、立竿见影省 Token**。
4. **L2 代码进化 + Go AST 确定性红线（`rsi lint`）**
   - 借鉴 `google-research/rrsi` 的开放编辑空间，但在 Go 中用「不可变内核 + 4 个正交钩子 + 外置不可写 `gatetests/` + `go/ast` 导入白名单/禁 `var`/`init`/`go`」彻底封死 L2 自毁与作弊路径。
5. **经验分层与主动遗忘原则（抗过强先验，承认一切都在变化）**
   - 借鉴 Dream-RSI 对“过早总结高层文字经验会堵死冷门路线”的警示，以及 CRSI/SIM 的跨代重验思想：
     - **事实地图 vs 可证伪假设**：`SKILL.md` 优先固化**事实地图**（接口路径、日志流名、时区差异、查询语法、源码入口、工具避坑）；历史排障剧本只作为**可证伪的候选假设**（必须标明先验一手证据与失效条件，绝不写成排他性死定论）。
     - **主动淘汰与新增同等重要**：当业务代码重构或底层模型换代时，旧经验可能从“拐杖”变成“路障”；靠 `/learn` 增量淘汰 + RRSI Pruner + `SIM revalidate` 消融剪枝定期卸载过时规则。
     - **原始 Trace 是真相，文字总结只是可重建视图**：永久保值的是 Layer 1 不可变 JSONL Trace 与确定性回归用例；模型跨代升级后随时可以推翻旧总结，让更强模型直接重读原始轨迹重新提炼。

### 2.2 明确砍掉或收紧的陷阱（避坑红线）

| 诱人但危险的设想 | 真实工程陷阱 | 蓝图定案 |
| --- | --- | --- |
| **透明自动大小模型接力（Dynamic Escalation）** | 切模型瞬间击穿 `pagent` 的 Prefix Cache（20K 上下文从 `CacheRead×0.2` 变为 `UncachedInput×1.0`，单次成本暴涨 5×），且轻模型脏前缀会严重污染 SFT 正样本 | **砍掉透明自动切换**；保留现有显式 `/model` 命令，将“用户主动切大模型救场”记为高纯度偏好事件 |
| **用本地 7B 替代全部 Critic** | 7B 抓不住“隐晦任务名泄漏 / 偷读 grader 逻辑”等语义作弊 | **分层**：`rsi lint`（确定性 AST）+ 可选 7B 做格式/预筛，语义红线审查必须保留强模型 |
| **直接用几百条私有轨迹重训通用 35B** | 任务分布高度偏斜（70%+ 偏代码审查/排错），极易引发 pagent 工具格式过拟合与通用推理能力灾难性遗忘 | 定位为 **「定向失败模式外科手术 LoRA」** + 强制混配开源通用数据 + Hold-out 内置 **2–3 条无工具纯推理哨兵任务** |
| **把 `eval/learned/` 存原始错误日志或先抽再脱敏** | 正则事后脱敏挡不住 LLM 写入自然语言的内部服务名/集群拓扑/业务 ID | 个人本地 `~/.config/pagent/skills/` 与 git 仓库物理隔离；共享/入库 `eval/learned/` 必须**先将标识符替换为占位符（`<URL>`、`<IP_ADDR>`、`<SERVICE_A>`、`<REQ_ID>`）再让 LLM 概括模式**，叠加 pre-commit 扫描兜底 |

---

## 3. 终局形态：3–6 个月后做成什么样？

刻意保持克制，只描述**真实可感知**的日常工作流：

### 3.1 日常使用体验
- **白天零打扰**：你照常在 `pagent` 写代码、审 PR、用 Chrome MCP 查线上问题；排完经典 Bug 随手敲 `/learn`；忘了敲也没关系，Auto-Learn 在后台给高 Delta 会话生成轻量 Draft，不弹烦人窗口。
- **夜间静默演化**：凌晨空闲时段（`cmd/rsi run` 预算封顶、轮数封顶）在独立 git worktree 跑 3–5 轮 RRSI，不碰 `main` 分支。
- **晨间 5 分钟审批**：打开终端看到一条简报——*“昨夜在 `path-resolution` 发现改进候选：eval +12.5%、加权成本 -4%、Hold-out 无退化，附 2 条 Auto-Learn Draft。”* 执行 `rsi review` 看 diff + 跑分表 + 典型 case 片段，满意就 `rsi merge`，有疑问就切 `/model claude` 讨论。

### 3.2 数据资产库形态（不是重型大数据平台，只是一个干净目录）

```text
runs/<domain>/
├── frontier.json             # 当前 incumbent、S* 与演化轨迹
├── history.jsonl             # 每条 edit 的假设、组件、ΔS/ΔC、裁决（RRSI）
├── attribution.jsonl         # 预测命中率与意外退化记分板
├── sim_memory.jsonl          # 跨模型迁移与消融重验日记（SIM）
├── failure_taxonomy.jsonl    # 日常与评测聚类出的 Top 失败模式索引
└── jobs/<job>/traces/*.jsonl # 不可变全量 Trace（含保留的原始 artifact 索引）

curation/                     # 离线策展 Sidecar（永不回写原始事件）
├── learn_inbox/*.yaml        # 待审批的 Auto-Learn Draft
└── tags/session_<id>.json    # curated_positive / step_dpo 标注引用

training_data/                # 一键导出的后训练资产（rsi export）
├── sft_vN.jsonl              # 净 SFT 样本（已按 origin 过滤、Assistant-only）
├── dpo_vN.jsonl              # Step-DPO 成对偏好（来自 HITL 拒绝与弯路分叉）
└── dataset_stats.json        # 任务类型分布与失败模式覆盖报告
```

### 3.3 迭代与发版节奏
- **Harness（L1 + L2）**：每 1–2 周自然产出 1–3 次 `rsi merge`，更新 `harness_fingerprint` 并记入 SIM；
- **跨模型重验（SIM）**：每 6–8 周跑一次 `rsi revalidate`（如 DeepSeek ↔ Claude ↔ GPT-6.3），清理仅对旧模型有效的拐杖；
- **小模型 LoRA（7B/8B 预演 → Qwen4-35B 正式训）**：第 2–3 个月先在 **Colab L4 用 7B/8B** 跑通全链路验证方法论；第 4–5 个月攒够 ~1000 条净 SFT + ~250 条 Step-DPO 对后，在单卡 A100 上针对 Top 2 失败模式训出首版 `qwen4-35b-pagent-v1` LoRA，经 `rsi revalidate` + 纯推理哨兵任务无退化后上线替换日常主力模型。

---

## 4. 五层统一总纲架构

```text
┌─────────────────────────────────────────────────────────────────────────┐
│  Layer 0: 运行态 Agent（pagent 主循环）                                    │
│  · 加载版本化 Harness（L1: harness/ + L2: internal/harness/hooks/）       │
│  · 交互式 /learn + 后台异步 Auto-Learn Delta 评分器                        │
│  · 内存固定 Ring Buffer 异步 flush 写入 Base Schema JSONL（主循环零 IO 阻塞）│
└────────────────────────────────────┬────────────────────────────────────┘
                                     │ Append-Only 不可变事件流
┌────────────────────────────────────▼────────────────────────────────────┐
│  Layer 1: 统一轨迹数据湖 & 离线策展（runs/ + curation/）                    │
│  · 日常会话与 eval Trace 共用 Base Schema；eval 专用字段放 ext 信封         │
│  · 原始工具输出 artifact 独立保真；curation/ Sidecar 离线回填金标/DPO 对    │
│  · 维护 failure_taxonomy.jsonl、history.jsonl、sim_memory.jsonl           │
└──────────────────┬───────────────────────────────────┬──────────────────┘
                   │                                   │
┌──────────────────▼──────────────────┐ ┌──────────────▼──────────────────┐
│  Layer 2a: 离线 RSI 引擎（cmd/rsi）  │ │  Layer 2b: 后训练数据工厂        │
│  · 三视角 Analyst/Digester           │ │  · cmd/rsi export (sft|dpo)     │
│  · Proposer（退火预算/探索槽/剪枝）   │ │  · 按 origin 去脚手架清洗        │
│  · rsi lint (AST) + 双层 Critic      │ │  · 分层配比 + 开源通用数据混配    │
│  · Worktree 编译 + gatetests 冒烟    │ │  · eval/ 沙箱封装 RLVR/GRPO 环境 │
│  · Algorithm 2 + GUARD Soft-HURT    │ │  · Colab L4(7B) / A100(35B) 训练 │
└──────────────────┬──────────────────┘ └──────────────┬──────────────────┘
                   └─────────────────┬─────────────────┘
                                     ▼
┌─────────────────────────────────────────────────────────────────────────┐
│  Layer 3: SIM 跨代治理与安全守卫                                           │
│  · rsi revalidate：换底层模型或上线新 LoRA 后对历史已合入机制做消融重验       │
│  · 负收益/冗余规则自动送入 B_t 剪枝集卸载，省 Token 并防过度束缚强模型       │
│  · Hold-out（含 2–3 条纯推理哨兵任务）独立健康度审计，永不进入 Selection     │
└─────────────────────────────────────────────────────────────────────────┘
```

---

## 5. 四道不可逆抽象（One-way Doors）与可插拔面（Two-way Doors）

### 5.1 One-way Doors（必须在 M0–M2 一次性锁死，改动会导致历史资产报废）

1. **Door 1：统一不可变 Trace Base Schema + `ext` 信封 + 旁路 `origin` 分类（不污染 `provider.Message`）**
   - 日常 `pagent` 会话与 `cmd/rsi` 评测共享同一 Base Schema（见 [RSI_DESIGN.md §5](RSI_DESIGN.md)），评测专用字段（`oracle_verdict`、`expected_output_hash`）装入可选 `ext` 对象（日常为 `null`）；
   - **明确拍板**：`origin`（`user` / `synthetic` / `hook` / `compaction`）+ `origin_subtype`（`continuation` / `guard_stop` / `tool_blocked` / `tool_denied` / `before_complete` / `user_model_switch`）**存在 Trace / SessionEvent 信封旁路层**，绝不向 `provider.Message` 塞入非 wire 字段，彻底保护四家官方 SDK 适配层与字节级请求重放；
   - 原始事件流**严格 Append-Only 不可变**，所有 `curated_positive` / Step-DPO 标注通过 `curation/` Sidecar 按 `event_id` 引用写入；主循环写内存 Ring Buffer、后台定时异步 flush，零阻塞交互体验。
2. **Door 2：`eval/tasks/` 冻结契约与 `eval/learned/` 抽象模式原则**
   - 一旦跑完 `baseline`，已有 `task_id` 与 `fixture_hash` 永久冻结（只增不改，CI/冒烟运行 `rsi smoke --assert-fixture-unchanged` 强制校核）；
   - `eval/learned/` **只存抽象故障模式（`pattern` + `variables_removed` + `trigger_conditions`），绝不存线上原始日志/域名/密钥**，叠加 pre-commit 密钥与内网域名正则扫描兜底。
3. **Door 3：L2 钩子契约版本化 + 外置守门测试 + AST 静态白名单**
   - `internal/harness/hooks/contract.go`（4 钩子 + 1 注册器）及所有 `View` 结构体显式带 `schema_version` 且树哈希锁定；
   - 守门测试永久外置在不可写的 `internal/harness/gatetests/`；`rsi lint`（`go/ast`）在 Critic 之前强制执行导入白名单、禁 `var`/`init`/`go` 与护栏内核 `min` 钳制。
4. **Door 4：技能库防腐三道闸（防 `/learn` 长出 50 个冲突垃圾 Skill）**
   - **写入相似度闸**：写入前对现有所有 Skill 计算轻量零依赖词袋/TF-IDF 相似度，`> 0.75` 强制进入“合并候选”，禁止重复新建；
   - **TTL 自动归档**：每张 Skill 记录 `last_invoked_at`，连续 60 天未被调用自动移入 `harness/skills/_archive/`（从索引剔除但不物理删除）；
   - **Topic 硬上限**：单 `topic` 命名空间最多 5 张活跃卡片，新增第 6 张时强制先合并或归档旧卡。

### 5.2 Two-way Doors（后期随时可换，不影响历史资产）
- Analyst / Digester / Proposer / Critic 的 Prompt 文案（`eval/prompts/`）；
- Policy 模型选择（DeepSeek ↔ Claude ↔ GPT-6.3 ↔ 本地 Qwen4-35B）；
- 具体 L2 钩子实现与 Skill 内容；
- 是否接入本地 7B 预筛模型、Nocturnal 触发节奏、LoRA 超参（rank / lr / alpha）。

---

## 6. 后训练数据治理规范（Data Governance，面向 7B 预演 → Qwen4-35B）

1. **数据供给速率现实账与分布防偏置配比**：
   - **供给现实估算**：个人 `/learn` 约 `0.5–1 条/天`（3 个月 ~50–100 条高金样本）；日常测试转绿且无护栏熔断的干净完成会话约 `2–4 条/天`（3 个月 ~180–350 条）；HITL 拒绝 + 理由约 `1–3 条/天`（3 个月 ~100–250 条 Step-DPO 偏好对）。评测 `eval` 合成轨迹分布偏斜，**严禁占主导**。
   - 私有金标池内部按来源分层抽样，约束比例 **`daily_session（含 /learn 上采样 ×3）: eval_curated : synthetic = 5 : 3 : 2`**；
   - 正式 QLoRA/LoRA 训练时与高质量通用开源 Coding/Tool-Use 数据按 **70% 通用 : 30% 私有轨迹** 混配（总训练规模 $\ge 2000$ 条），守住通用基座能力。
2. **三类训练样本导出规则（`cmd/rsi export`）**：
   - **SFT / Context Distillation**：过滤 `validity == ok` 且 `StoppedByGuard == false`；强制 **Assistant-only Loss Masking**（彻底 mask 掉工具输出）；按 `origin` 剥离 `synthetic`/`hook` 脚手架痕迹，并支持故意隐藏 `SKILL.md` 输入以实现把技能烧录进权重的上下文蒸馏。
   - **Step-Level DPO**：优先抽取**同前缀分叉对**（`tool_denied` + 用户理由纠正、显式 `/model` 救场分叉、同题 `k=3` 中 1 过 1 挂的首分叉步）。
   - **Multi-Turn RLVR / GRPO**：直接将 `eval/tasks/`（隔离 fixture + 确定性 `go test`/编译 Verifier）封装为 Reward Server，奖励 = `确定性通过 × 效率系数（步数与 WeightedUnits）`。
3. **上线防退化验收**：新权重必须同时通过 **SIM `rsi revalidate`**（对目标失败模式提升 $\ge 10\%$）+ **Hold-out（含 2–3 条无工具纯推理哨兵任务）无退化**。

---

## 7. 总体演进阶段与北极星指标

[实施路线与验收标准](RSI_DESIGN.md) 自第 8 轮起优先验证开发场景中的单条经验与自我纠错，再做选择、组合和淘汰。一次任务内允许根据代码、工具结果和测试证据修正首稿。跨会话学习从本地记录信号开始，经验草稿经独立验证和确认后才进入日常使用。

| 阶段 | 对应里程碑 | 目标周期 | 北极星验收指标 |
| --- | --- | --- | --- |
| **Phase 0：可观测与冻结底座** | **M0（已完成）+ M1a + M1b** | 现在 ～ 2–3 周 | M0 版本化 Harness 与 `/learn`+`read_skill` 基础版上线；M1a 锁定 Trace 旁路 `origin` Schema + Runner；M1b 完成真实 Trace 失败模式聚类并建成 `6–8` 题 × `k=3` 专项 Train + `5–6` 题 Hold-out（含纯推理哨兵），baseline 通过率稳定在 25%–75% |
| **Phase 1：人机协同 `/learn` + L2 安全笼** | **M2 + M3a** | ～ 1 个月 | `/learn` 日常跑顺（Auto-Learn 先静默记信号 2 周以校准阈值）；L2 4 钩子 + `gatetests/` + `rsi lint` + `kernelCap` 钳制全绿；纯函数 RRSI 引擎单测 100% 覆盖；完成首次零 GPU `SKILL.md` 蒸馏压缩验证 |
| **Phase 2：L1/L2 自动演化与跨模型重验** | **M3b + M3c + M4 + Auto-Learn 激活** | ～ 3 个月 | RSI 稳定产出 $\ge 3$ 个经 SIM 跨模型重验仍保持正收益的 Harness 改进；晨间审批 $\le 10$ 分钟；累计私有高纯度净轨迹 $\ge 200$ 条（含 `/learn` $\ge 50$ 条）、Step-DPO 对 $\ge 150$ 条；在 Colab L4 上完成 7B/8B 混配预演闭环 |
| **执行与反馈** | [M5 持续自我纠错与经验进化](M5.md) | 持续观察 | 尽早发现反证，减少重复探索和用户重复指导，同时跟踪误改与成本 |
| **Phase 3：35B 专属小模型双飞轮闭环** | **后续训练（35B LoRA + RLVR）** | ～ 5–6 个月 | 针对 Top 2 失败模式训出首版 35B 定向 LoRA，在 SIM Hold-out 上较基座提升 $\ge 10\%$ 且纯推理哨兵零退化；经 `rsi revalidate` 自动剪枝冗余旧 Skill，正式开启第二代螺旋上升 |
