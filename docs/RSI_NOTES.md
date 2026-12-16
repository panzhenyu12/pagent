# Agent RSI（Harness 递归自我改进）论文调研与 pagent 落地映射

> 核心前提：**冻结底层大模型权重，只递归进化外层的 Agent Harness（System Prompt、Skills、工具规则、护栏阈值与记忆）**——与 `pagent` 的「Thin Loop + Thick Harness」理念高度同构。
>
> **阅读说明**：本文为早期论文调研笔记；项目落地目录路径、架构边界与实施里程碑均以总纲 [RSI_BLUEPRINT.md](RSI_BLUEPRINT.md) 及工程详设 [RSI_DESIGN.md](RSI_DESIGN.md) 为准。

---

## 1. Google 2026 年 9–11 月四篇核心 RSI 论文

| 论文简称 | 发布时间 & 机构 | arXiv / 代码 | 一句话核心定位 |
| --- | --- | --- | --- |
| **Dream-RSI** | 2026-09 · Google / DeepMind 等 | `arXiv:2609.14858`<br>`zhengkid/Dream-RSI` | 在历史探索构成的发现树里「做梦」复盘，递归优化搜索与探索策略 |
| **RRSI** | 2026-09（10月更新）· Google Cloud AI Research | `arXiv:2609.24972`<br>`google-research/rrsi` | 给 Harness 自进化加正则化，防止越改越复杂、过拟合评测集 |
| **SIM (CRSI)** | 2026-11 · Google Cloud AI / DeepMind | `arXiv:2611.18856`<br>`lucasxinyu.github.io/sim` | 给 Harness 进化写结构化「日记（SIM）」，换新任务或新模型后持续演进 |
| **GUARD** | 2026-11 · Google Cloud | `arXiv:2611.23476` | 无标准答案场景下，通过原子检查清单 + 双层验收 + 防退化门控稳定进化 Harness |

> **排雷备忘**：2026-09-14 同期流传的 **《RSIAgent: Autonomous Exploration for Recursive Self-improvement》**（`arXiv:2609.15364`）并非 Google 出品，作者来自 **Aether AI、UCSD 和 UIC**，检索与引用时注意区分。

---

## 2. 各篇核心方法拆解

### 2.1 Dream-RSI（*Recursive Self-Improvement through Evolving Worlds*）
- **机制**：底层执行 Agent 权重不动；每次任务的尝试轨迹沉淀为一棵**发现树（Discovery Tree）**，上层编排器在历史发现树上离线「做梦」推演，迭代出更高胜率、更低预算的探索策略。
- **效果**：在算法工程（Lasso 求解器）、数学优化与 GPU Kernel 优化上大幅降低发现成本（GPU Kernel 迭代代数减少 1.79×–2.43×，部分基线预算节省 >50×）。

### 2.2 RRSI（*Regularized Recursive Self-Improvement of Agent Harnesses*）
- **痛点**：让模型自动修改自己的 Prompt / 工具接口 / 编排代码时，容易塞入针对特定测试题的硬编码补丁，导致测试集涨分但未见任务退化。
- **机制**：不缩窄 Harness 可编辑空间，而在演化环路两端加正则化约束：
  - **提议端（Proposal）**：惩罚复杂度膨胀，鼓励简洁、可泛化的改动；
  - **筛选端（Selection）**：过滤任务特化补丁，并做抗噪基线校验。
- **效果**：跨 3 领域 8 基准演化集最高 +14.1 分，6 个未见泛化集全线正收益（最高 +4.7 分）且 Token 更省。

### 2.3 SIM / CRSI（*Self-Improvement Memory*）
- **痛点**：底层模型换代（如从上一代切到新一代）或任务域迁移后，旧 Harness 怎么延续进化？
- **机制**：维护结构化的进化记忆 **SIM**，记录每轮修改针对的根因、尝试过的改法与验证成败。
- **关键结论**：
  - 带着 SIM 迁移到新任务/新模型，比只继承最终 Harness 高 **3.60–11.33 分**；
  - **旧经验不能盲目照搬**：换到新一代更强模型后必须重验旧补丁，否则可能比从头优化略低 **0.8 分**（某些针对弱模型的繁琐约束反而束缚了强模型）。

### 2.4 GUARD（无参考答案场景的稳定自进化）
- **机制**：
  1. 执行前先将模糊任务拆为原子化 **Task Checklist**；
  2. 执行后做 **沙箱确定性检验（测试/编译/命令退出码）+ 语义逐项打分** 双层验收；
  3. 用后悔度（Regret）与防退化门控驱动 Prompt、Skills、工具规则与记忆的稳定演进。

---

## 3. 在 `pagent` 中的工程落地映射

`pagent` 现有架构天然就是一套极佳的 RSI 实验台：

| RSI 核心组件 | `pagent` 现有底座 | 下一步演进落点 |
| --- | --- | --- |
| **可编辑 Harness 表面** | `SystemPrompt` + `skills/*/SKILL.md` + `LoopGuard`/`OutputGuard` 参数 | 抽离为版本化的 `harness/` 配置包，每次进化产出独立 diff + 版本号 |
| **轨迹与发现树（Dream-RSI）** | `internal/agent/session_store.go`（Append-Only JSONL） | 升级为 `eval/traces/*.jsonl`，记录完整步态、工具耗时、失败根因，支持离线复盘 |
| **无标准答案验收（GUARD）** | `exec` 工具 + `eval/` 目录 | 实现 `Checklist -> 确定性命令验收 + LLM-as-Judge 逐项打分 -> 防退化门控` |
| **防过拟合正则化（RRSI）** | `eval/` 训练集 + 未见留出集 | 提议 Prompt 加简洁性/泛化约束 + 留出集（Hold-out）回归校验 + 复杂度惩罚 |
| **跨模型进化日记（SIM）** | 四大协议热切换（`responses` / `chat` / `claude` / `gemini`） | 维护 `eval/sim_memory.jsonl` 记录「根因 → 改动 → 指标变化」，换模型后自动触发旧补丁重验（Re-validation） |
