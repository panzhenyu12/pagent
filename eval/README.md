# M1b 评测记录

2026-12-21 · DeepSeek Flash · Responses · high · Harness `124766a6`

本轮用三个脱敏的 /learn 案例主题构造合成数据，分别覆盖请求重试归因、服务关停时序和提交重放。首次启动时工作区没有日常会话 Trace。下列结果只描述这批合成任务，日常使用中的高频失败仍待验证。

## 后续实验

[M3d 连续经验演化](../docs/M3d.md) 用 `python3 -B eval/replay_stream.py` 和 `python3 -B eval/stream_impact.py` 离线核对[20 轮筛选、两批留出和历史补丁迁移](experiments/m3d/)。实际评测通过 `rsi stream-batch` 调用配置中的策略与导师，不执行任何模型生成的代码。

[M3b 开发任务复核](../docs/M3b-dev-check.md) 用 `python3 -B eval/replay_dev_check.py` 复算[通过率、内容纠错与成本](experiments/m3-dev/results.json)。增加 `--verify-runs` 会读取本机轨迹，核对脚本起点，重建 Go 项目测试首稿和最终修改，检查下游调用。

[M3b 复核后二次校验](../docs/M3b-final-check.md) 用 `python3 -B eval/replay_final_check.py` 验证[配对汇总](experiments/m3-final-check/results.json)。持有原始记录时，增加 `--verify-runs` 可调用本地 `rsi check-final` 重放校验和只读补页，不请求模型。

[M3b 冲突行号复测](../docs/M3b-stability.md) 运行 `python3 -B eval/replay_stability.py`，用本地 `bin/rsi` 重判[数值快照](experiments/m3-stability/results.json)。加 `--verify-runs` 时校验本机记录并在训练首稿的可见证据上复查最终答案。两种模式均不调用模型。

[M3b 非格式纠错](../docs/M3b-outcomes.md) 用 `python3 -B eval/replay_outcomes.py` 复算三批通过率、内容错转对和成本。`--verify-runs` 在持有本机记录时重建所有首稿及复核边界，重新计算触发与定位行号。复核规则和预案见[实验目录](experiments/m3-outcomes/)。

[M3 验收](../docs/M3-acceptance.md) 用 `python3 -B eval/replay_confirm.py` 调用本地 `bin/rsi` 重判三组筛选，用 `python3 -B eval/replay_m3_close.py` 复算第三版按需复核。两者默认使用[数值快照](experiments/m3-close/)，加 `--verify-runs` 可核验原始记录。

[M3c 首轮与复测](../docs/M3c.md) 比较首稿、通用、固定和矛盾触发复核。运行 `python3 -B eval/replay_m3c.py` 离线复算两版配对结果。使用 `--verify-runs` 时需本机原始轨迹和 Go 工具链。

[M3b 第 10 轮](../docs/M3b-round-10.md) 在[开发集](dev-combine/)和[迁移集](dev-combine-transfer/)上比较字段映射、状态重建、证据检查及其组合。运行 `python3 -B eval/replay_m3b_r10.py --details` 复算每个因素的增量贡献。追加 `--verify-runs` 可核对本地第 9 轮原始答案、第 10 轮全部首稿和复核。运行 `python3 -B eval/test_m3b_r10.py` 在临时目录重建题目并检查筛选结果。

[M3b 第 9 轮](../docs/M3b-round-9.md) 增加 [8 道开发题](dev-route/)和 [4 道迁移题](dev-route-transfer/)。用 `python3 -B eval/replay_m3b_r09.py` 复算原始通过数、纠错率和成本。追加 `--verify-runs` 时需要第 8、9 轮的本地轨迹及 Go 工具链。执行 `python3 -B eval/test_m3b_r09.py` 可在临时目录核对题目、答案和受控首稿。

[M3b 第 8 轮](../docs/M3b-round-8.md) 增加 [8 道开发题](dev-review/)和 [4 道迁移题](dev-transfer/)。运行 `python3 -B eval/replay_m3b_r08.py` 离线复算，自带原始轨迹时可追加 `--verify-runs` 核验首稿、工具结果和复核边界。生成脚本和评分器由 `python3 -B eval/test_m3b_r08.py` 在临时目录重建并核对。

[M3b 第 7 轮](../docs/M3b-round-7.md) 用 `rsi skill-pair` 固定加载两版 Skill 正文。执行 `python3 -B eval/replay_m3b_r07.py` 复算通过率、成本、运行顺序和逐题剔除结果。追加 `--verify-runs` 可检查本地请求摘要、交替顺序和逐步用量。

[M3b 第 6 轮](../docs/M3b-round-6.md) 比较无技能、初始模板与演化正文。运行 `python3 -B eval/replay_m3b_r06.py` 离线核账，追加 `--verify-runs` 核验本地六轮判定、技能内容和诊断轨迹。

[M3b 第 5 轮](../docs/M3b-round-5.md) 区分工具可见、实际调用与未调用。执行 `python3 -B eval/replay_m3b_r05.py` 复算配对与成本，追加 `--verify-runs` 核对五轮本地判定和本轮调用结果。

[M3b 第 4 轮](../docs/M3b-round-4.md) 比较自然采样、首稿和复核成本。运行 `python3 -B eval/replay_m3b_r04.py` 离线复算，追加 `--verify-runs` 校验本机原始轨迹和四轮判定。

[M3b 第 2–3 轮](../docs/M3b-rounds-2-3.md) 包含同期原版复测、`retry-origin` 逐键复算和 L2 触发成本。运行 `python3 -B eval/replay_m3b_followup.py` 读取脱敏快照，追加 `--verify-runs` 核对本地试验、轨迹、候选提交和晋级判定。

[M3b 首轮自动演化](../docs/M3b.md) 记录提案修订、专项筛选和留出审计。用 `python3 -B eval/replay_m3b.py` 重算通过率与 Token 用量，追加 `--verify-runs` 核对本地轨迹。

[M3a 筛选回放](../docs/M3a.md) 用 10 组对照检验晋级条件。运行 `python3 -B eval/replay_selection.py` 使用仓库内的脱敏快照，加 `--verify-runs` 可额外核对本地原始记录。

[RSI 03 收尾复核](review-experiment.md) 对比两版 `BeforeComplete` 的纠错、误改与 Token 开销。另有三道独立时序迁移题。候选保留在实验目录，未改变默认行为。

[专项扩题与会话分析](trace-expansion.md) 单独记录 6 道 `/learn` 衍生题和 3 道 Modao Pi 故障分析题的首次标定、错误分布与复测命令。

[RSI 02 计算校验](calculation-experiment.md) 已将逐键核对规则纳入默认提示，当前指纹 `4f890ad7`。在相同的检索 V2 工具上，两批专项对照从 24/36 提升到 32/36。下表保留首次标定数据，复跑旧提示请指定 `-harness eval/experiments/02-control`。工具版本也需单独核对。

## 初始结果

| 数据集 | 通过 | 通过率 | 每次平均加权用量 | 题内噪声阈值 δ |
|---|---:|---:|---:|---:|
| 初版训练 train-v1 | 14/18 | 77.8% | 7,194 | 11.52 个百分点 |
| 通用训练 train-v2 | 21/24 | 87.5% | 14,749 | 12.38 个百分点 |
| 专项训练 focused-v1 | 12/18 | 66.7% | 25,149 | 26.24 个百分点 |
| 独立留出 heldout-v1 | 12/15 | 80.0% | 2,160 | 未用于标定 |

四轮共 75 次试验，均有效，无超时或基础设施错误。按 Trace 计，未缓存输入 144,979 tokens、缓存读取 492,800 tokens、输出 181,251 tokens（含推理）。数值不含接入探测。加权用量采用项目权重，实际账单以网关为准。

- 初版训练包含 `tasks/` 中除 relay-billing 和 replay-series 外的六题。通用训练新增这两题。不同题集间的分数差不能解释为改进幅度。
- `focused/` 每类两题，保留了通用训练中的 drain-window、replay-series、retry-ledger 三题，并增加修订覆盖、跨分支回放、动态路由三题。两组训练结果不可合并当独立样本。后续以专项集为主，`tasks/` 做基础回归。
- `heldout/` 包含三道独立文件题、两道无工具推理哨兵。只看汇总，不根据留出题改提示词或选择专项题。
- 试验运行在未提交工作树上。运行记录中的 Git HEAD 仅为父提交，复测还需要本次工作树代码、任务定义和固定的 fixture 哈希。运行产物仅存本地 `runs/m1b/`，不提交原始 Trace。
- 专项集首次进入 25%–75% 区间，尚未跨轮确认。按 2,000 次题内重采样、seed 42、z=1.8 算得 δ=0.26244。相同 18 次有效试验下需净增至少 5 次通过才能超过该阈值。小样本下很难分辨细微变化。

## 专项集失败复盘

| 任务 | 通过次数 | 失败试验中的可观察事实 |
|---|---:|---|
| drain-window | 3/3 | 本轮全部通过 |
| drain-revisions | 2/3 | t1 只执行一次默认检索，jobs.csv 超过单文件匹配上限 |
| relay-switch | 2/3 | t1 对 routes.csv 只看了 20 行，文件共 25 行。后续补读集中在 requests.csv |
| replay-branches | 2/3 | t2 只检索了前 50 条分支历史，未继续读后续事件 |
| replay-series | 2/3 | t2 未读全历史，结果包含后续应撤销的补丁 |
| retry-ledger | 1/3 | t2 只做一次默认检索。t0 补读了后续行，仍算错最终请求数和总额 |

**优先验证检索完整性。** 6 次失败中有 4 次只执行一次默认 `rg_search`，另 1 次显式限制了检索条数且没有补齐路由表。原版工具每文件默认上限 50，超过上限时没有缺失提示。OutputGuard 只能看见 rg 已返回的内容。后续在同一专项集完成了[第一次 RSI 检索实验](rg-experiment.md)，分别记录了截断提示、补读覆盖、通过率和加权成本。

## 复测

在 pagent 根目录运行。以下检查只读本地文件，使用 Go 和 Python 标准库。

```sh
for split in tasks focused heldout focused-v2 trace-cases temporal; do
  rsi smoke -tasks "eval/$split" -assert-fixture-unchanged
done
python3 eval/check_ledgers.py
python3 -B eval/check_focused_v2.py
go test ./internal/rsi -run 'TestM1B|TestReadOnlyTrial'
```

下列命令会调用网关并按用量计费。每次使用新的输出目录，防止已有 JSONL 被当作待续会话。命令省略 `-temperature`，[DeepSeek 思考模式](https://api-docs.deepseek.com/zh-cn/guides/thinking_mode/) 下该参数不生效。seed 仅控制离线统计重采样。

```sh
run="runs/m1b/$(date -u +%Y%m%d-%H%M%S)"
rsi baseline -tasks eval/focused -out "$run" -k 3 -concurrency 3 -max-steps 10 -max-tokens 8192 -budget 90000
rsi calibrate -in "$run/trials.jsonl" -out "$run/recheck.json"
cmp "$run/calibration.json" "$run/recheck.json"
```

通用集可将 `-tasks` 换成 `eval/tasks`。独立留出集使用 `rsi eval -tasks eval/heldout -k 3 -concurrency 2 -max-steps 10 -max-tokens 8192 -budget 90000`。未经审核的任务定义不能直接运行，本批所有文件题均为 `read_only`，只注册 `rg_search`、`read_file`、`read_artifact`。所有题的评分器仅做整行正则匹配。其他自定义任务可能注册 Shell 和写入工具，评分器也可以执行命令。

## 待验收

按工作区运行 `rsi analyze`，结合实际失败会话的本地 Trace 人工核对误判、漏读、重复调用与审批拦截。将出现频率最高的三类失败转为脱敏且可独立判分的新任务，再复测稳定性。避免上传原始会话、模型推理字段、工具输出或凭证。
