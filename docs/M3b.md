# M3b · 第一轮自动演化

[第 4 轮](M3b-round-4.md) 已完成收尾校验和触发子集评估，候选因专项集无触发未晋级。

后续[第 2–3 轮及首轮复测](M3b-rounds-2-3.md) 已完成。首轮降本方向复现，准确率优势未能复现。新增可选的分组汇总钩子，以下保留首轮实施记录。

**候选 `c62b4da` 通过降本筛选和独立留出审计。** 专项集多通过 2 次，原始 Token 减少 46,900，加权用量下降 14.62%。通过率提高 11.11 个百分点，仍在 22.97 个百分点的题内噪声阈值以内。单轮结果支持保留为下轮实验基线，尚不足以证明稳定提升。

## 结果与费用

| 题集 | 对照 → 候选 | 原始 Token | 原始变化 | 加权用量 | 加权变化 |
|---|---|---:|---:|---:|---:|
| 专项 focused-v2 | 12/18 → 14/18（66.7% → 77.8%） | 451,491 → 404,591 | −10.39% | 639,711.6 → 546,173.8 | −14.62% |
| 留出审计 | 11/15 → 14/15（73.3% → 93.3%） | 28,514 → 29,680 | +4.09% | 32,853.8 → 33,012.4 | +0.48% |

两组分别判定。单看用量，33 次对照共 480,005 Token，33 次候选共 434,271 Token，下降 9.53%。专项集的输出从 130,017 降到 107,542，缓存读取从 252,288 降到 226,304，未缓存输入从 69,186 升到 70,745。推理 Token 已包含在输出内。

| 导师阶段 | 调用次数 | 原始 Token | 加权用量 |
|---|---:|---:|---:|
| 分析 | 1 | 2,023 | 3,121 |
| 提案及修订 | 2 | 2,867 | 4,121 |
| Critic 初审及复审 | 2 | 1,884 | 2,448 |
| 合计 | 5 | 6,774 | 9,690 |

**本轮共报告 921,050 Token，1,261,441.6 加权单位。** 包含对照、候选、留出和导师。最初尝试 Claude Sonnet 5.5 时网关返回 503，没有提供用量。随后用 GPT 6.3 Astra 完成全部导师步骤，沿用已验证的对照。不同模型采用同一套项目权重用于比较，实际费用以网关账单为准。

## 改了什么

`a0beeb2` 的原始提示指纹为 `4f890ad7`。自动分析发现，带重复更新、撤销和条件排除的两道题共失败 4/6 次，工具没有报错。导师推测模型可能混淆历史事件与最终状态。首版提案要求所有重复更新都保存历史。Critic 以 `REGRESSION` 拒绝，理由是只求最终状态的计算会平白增加工作。唯一一次修订通过复审。

候选只向 `harness/system_prompt.md` 末尾追加以下规则，指纹变为 `a633de73`。

> For repeated updates, track only current state per key when final state alone matters. When historical occurrences are requested, separately record qualifying events using eligibility at the specified time, invalidate only those covered by reversals or exclusions, then select the requested occurrence from the surviving history.

| 专项任务 | 对照 → 候选 | 归因 |
|---|---|---|
| replay-first | 1/3 → 1/3 | 预测受益，持平 |
| replay-last | 1/3 → 2/3 | 预测受益，改善 |
| retry-origin | 3/3 → 2/3 | 未预测到的回退 |
| retry-boundary | 3/3 → 3/3 | 持平 |
| expiry-cutoff | 2/3 → 3/3 | 额外改善 |
| shutdown-cutoff | 2/3 → 3/3 | 额外改善 |

按同题同序号配对，4 次错转对，2 次对转错。Soft-HURT 为 2 − 0.5 × 4 = 0，未触发退化守卫。两侧各有一次截断后空答案，分别出现在对照的 `replay-last` 和候选的 `replay-first`，均按失败计入全部用量。下一轮的分析摘要会区分回答截断与工具截断。

两侧都是独立采样。题内阈值、配对翻转和导师假设都不能单独证明因果。留出集仅 15 次，结果只作为晋级前的退化检查。下一轮应优先复测两道重放题与 `retry-origin`，不根据留出题改提示。

## 自动流程

1. `rsi run` 每次只执行明确指定的一轮。在 `runs/<domain>/incumbent` 建立专用 `pzy/evolve/<domain>` 工作树，从已提交版本构建。每轮重新测对照，满足 [M3a](M3a.md) 的定期刷新要求。本轮先在隔离工作树启动对照，再由编排器校验并接续。DeepSeek Flash、Responses、high，默认每题 3 次，并发 3，最多 10 步，每次输出上限 8,192，单题加权预算 90,000。
2. [摘要器](../internal/rsi/digester.go) 并发核对任务、输入文件、模型参数、提交、评分和轨迹用量。只向分析器传匿名编号、固定特征、成败、步骤和用量。一次分析覆盖失败、成功习惯和效率三个视角。模型调用独立、无工具，留出明细不参与提案。
3. [提案器](../internal/rsi/propose.go) 要求给出影响预测、纠错依据、保持已有行为的方法及迁移场景。每轮选择一个改动，支持追加通用提示，或为固定的 `BeforeComplete` 单行格式复核模板填写文案。模板只在空管线时可选。模型无法指定文件路径、命令或任意 Go 源码。
4. [Critic](../internal/rsi/critic.go) 先在本地拦截题号、敏感字段、评分路径和特化内容，再独立审查泄漏、特化、作弊、越权、无条件增加工作以及行为回退。最多修订一次，仍被拒绝则停止。控制器在 detached 工作树生成提交，核对唯一文件、逐字节内容、组件归属和冻结树，执行 AST 检查、门控竞态测试、编译和冒烟。
5. 候选通过 [配对筛选](../internal/rsi/selection.go) 后才测双方留出集。留出不容许缺对、总体分数下降或关键题严重退化。通过后只快进本地实验分支并打标签。首轮标签为 `rsi/m3b-first/r01`。主分支和日常默认提示保持原样。SIM 账本记录训练决策，最终晋级状态读取 `result.json` 的 `outcome`。

## 复现与操作

仓库内的[脱敏快照](../eval/experiments/m3b-first/round.json)只保存训练题的配对分数和四项用量、留出汇总及各阶段用量。离线复算使用实际的 `readjudicate`，无需 API 密钥。

```sh
go build -o ./bin/rsi ./cmd/rsi
python3 -B eval/replay_m3b.py
# 额外核对本机 66 条试验和原始轨迹
python3 -B eval/replay_m3b.py --verify-runs
./bin/rsi heldout -domain m3b-first -round 1
./bin/rsi status -history runs/m3b-first/sim_memory.jsonl
```

以下命令会在新目录启动真实模型评测。在本机的已完成目录上，用相同参数运行同一轮只返回已存结果。

```sh
./bin/rsi run -domain m3b-first -round 1 -mentor responses:gpt-6.3-astra
```

- `-rounds` 是总计划上限，默认 12。单次命令只跑一轮。`-round-budget` 默认 6,500,000 加权单位，按阶段预留额度并在返回时核账。正在进行的调用可能越过预算边界。创建 `runs/<domain>/STOP` 会在阶段边界停机。
- 冻结参数和模型结果分阶段保存。导师首次调用未取得结果时可切换导师。已完成的步骤核对输入摘要后复用。若评测中断且只写出部分轨迹，拒绝覆盖或自动再次付费。保留该目录以便排查。
- `rsi heldout` 仅显示本轮已经生成的审计汇总。未通过训练筛选时不产生留出结果。
- 本轮验证了 L1 提示改动。L2 目前限于固定模板。设计中的 3–5 轮稳定性验收和真实 L2 候选对照仍待进行。
