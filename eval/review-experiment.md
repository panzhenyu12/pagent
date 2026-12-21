# RSI 03 · 在 BeforeComplete 核对事件顺序和输出

2026-12-21 · DeepSeek Flash Responses · high · Harness `4f890ad7`

**暂不默认启用。** 在完全相同的 9 份历史首稿上，选择性复核修正了 3 份错误，另外 6 份保持正确。但 3 份错误都来自同一道题。两版各自新采样的会话题首稿都已达 9/9，复核只增加了用量。专项题中，全面复核的收益不足以覆盖成本，选择性复核改对了一处格式错误。

## 怎样比较

- 冻结 [RSI 02](calculation-experiment.md) 提示、工具顺序、[专项与会话题](trace-expansion.md)、输入文件和整行评分器。仅通过 Go overlay 替换 `internal/harness/hooks/pipeline.go` 的实验实现。默认 CLI、模型思考等级和内核不变。Harness 指纹只标识提示和配置，比较时还需区分 overlay。
- 各版本分别新采样，每题 3 次。对照取**同一条轨迹里第一次完整收尾的回答**。钩子只在收尾阶段提议一次复核，之前的模型调用、工具返回和用量完全共享。未触发时按首稿计分和计费。两次在线采样的首稿不同，不能用两个版本的最终分差替代复核增益。
- [分析脚本](compare_review.py) 按 `origin=hook` 和 `origin_subtype=before_complete` 分割。按内核规则拼接自动续写，有工具调用时重置正文片段。逐步核对模型、思考档位、工具、用量和最终评分。离线重判首稿，参考答案不进入提示或工具。复核后的数字包括首稿成本。
- 原始 Token 为未缓存输入、缓存读取、缓存写入与输出之和。输出已含推理。加权用量分别乘 1、0.2、1.25 和 4。它是项目内部成本指标，实际账单以网关为准。
- 各版本的 27 次新采样与 9 次迁移试验共 63 次。另在同样的 9 份历史首稿上分别回放两版，共 18 次。全部正常完成，无超时、熔断或最终截断。所有组均未观察到把正确首稿改错的情况。独立留出集未参与本轮选版。

## 复核策略

[全面复核](experiments/03-review/overlay.json) 在命中记录、时序、筛选和输出要求后复核一次。分别检查目标事件和后续条件、生效区间和重复事件、最新记录与分组汇总。提示要求直接复用上下文。模型在一份 `retry-origin` 复核中仍追加了 3 次工具调用，用量已计入。

[选择性复核](experiments/03-review/selective.json) 是看到第一版结果后提出的第二个候选。用户显式指定字段模板且答案缺少分隔符时，只要求复核格式。需要根据后续事件判断某个匹配位置是否有效时，要求用一次聚焦的 `rg_search` 提取相关事件，再按完整键核对位置和资格。普通汇总直接放行。两个版本都没有题名、固定字段值或参考答案分支。工具仅开放只读检索、读文件和读溢出内容。提示里对工具次数的要求没有替代内核硬限制。

## 新采样结果

| 方案和题集 | 触发次数 | 首稿 → 最终 | 修正 / 改错 | 平均原始 Token | 平均加权用量 |
|---|---:|---:|---:|---:|---:|
| 全面 · focused-v2 | 18/18 | 12 → 15 / 18 | 3 / 0 | 17,665 → 33,188（+87.87%） | 27,238 → 45,293（+66.29%） |
| 全面 · trace-cases | 9/9 | 9 → 9 / 9 | 0 / 0 | 6,572 → 12,684（+92.99%） | 11,579 → 18,259（+57.69%） |
| 选择性 · focused-v2 | 1/18 | 15 → 16 / 18 | 1 / 0 | 24,259 → 25,190（+3.84%） | 34,314 → 34,599（+0.83%） |
| 选择性 · trace-cases | 3/9 | 9 → 9 / 9 | 0 / 0 | 7,019 → 10,194（+45.23%） | 12,204 → 14,039（+15.04%） |

全面复核把专项题从 66.7% 提到 83.3%。`retry-boundary` 一组总和从 317 修正为 314，`retry-origin` 补齐了两个组的遗漏，`shutdown-cutoff` 更正了两组数量与损失。三份提交重放错误都没改对。按[项目标定方法](../docs/RSI_DESIGN.md)对首稿重采样，增幅 16.67 个百分点低于 δ 25.58 个百分点，加权开销也超过净增三次对应的 40% 参考上限。

选择性复核把专项题从 83.3% 提到 88.9%，修正了 `replay-first` 把字段内的斜线写成逗号的问题。增幅 5.56 个百分点低于 δ 8.33 个百分点。余下两份失败分别漏了一个有效键、在正确末行之前输出了草稿文字。两次都未触发。这里的 δ 是项目针对独立采样设定的筛选参考，不能直接解释成配对实验的显著性检验。

## 复现历史错误

[回放程序](experiments/03-review/replay/main.go) 只使用本地 `runs/m1b/trace-cases` 的合成题基线。重放旧模型响应，在隔离的只读目录重新执行工具，逐条校验历史与首稿。只有钩子要求继续时才调用网关。旧步骤用量保留在评测记录中以维持预算，算新增费用时扣除。两版使用同一批首稿，不能把 18 次回放当作 18 份独立样本。

| 方案 | 复核次数 | 通过 | 总原始 Token | 总加权用量 |
|---|---:|---:|---:|---:|
| 原首稿 | 0 | 6/9 | 50,339 | 87,064.2 |
| 全面 | 9 | 7/9 | 102,854（+104.32%） | 153,947.4（+76.82%） |
| 选择性 | 3 | 9/9 | 80,213（+59.35%） | 107,156.4（+23.08%） |

三份 `tool-validation` 首稿都把第 4 次调用当成最后一次目标事件。全面复核修正其中 1 份，选择性复核每份追加 1 次检索，全部改回第 2 次。其余六份原本正确，选择性版本直接放行。这个结果说明定向检索能修复这组旧错，尚不能据此估计日常净收益。

## 迁移检查与修订

冻结第二版后，用 [独立生成的三题](temporal/) 检查发货后未送达、首次告警后确认、最终批次状态。每题三次。生成器用顺序遍历和 SQLite 两条路径核对答案。

- 选择性复核触发 6/9 次，8/9 → 9/9。原始 Token 从 30,694 增到 62,518（+103.68%），加权用量从 28,650.6 增到 49,657.2（+73.32%）。唯一改正是发货题末尾多出的 `data`。这组没有证据表明时序计算得到改善。
- 复盘发现第二版也会在“首次”问题上要求验证“末次”。[收紧版](experiments/03-review/strict.json) 只在明确要求末次、且没有首次或混合要求时启用定向检索。字段分隔符检查独立保留。
- 对第二版 45 份已存首稿执行[离线核验](experiments/03-review/replay/audit.go)。仅跳过 3 次首稿全对的首次告警复核，其余 42 次的提示和放行决定一致。按已记录用量扣除这三次，迁移题可保留 9/9，预计用量 46,690 Token、38,269.4 加权单位。该数字是离线推算，收紧版未另跑在线试验。

**本轮新增 1,401,619 原始 Token，合计 1,865,370.2 加权单位。** 其中复核额外消耗 493,965 Token。两次回放均扣除了已有的 50,339 Token，未把首稿重复计入新增用量。

**结论**　保留收紧版用于后续实验，日常仍使用 RSI 02 提示和空钩子。下一轮优先测试显式单行约束、字段数量等可从首稿直接发现的矛盾。对无可见异常的答案，额外模型调用的成本需要在更多独立错误上验证。

## 复测

以下命令在 pagent 根目录执行。三个 overlay 分别对应全面、选择性、收紧版。它们只用于实验构建。钩子 AST 检查单独执行，未将当前跨多轮未提交的 HEAD 作为可信内核基线。

```sh
exp=eval/experiments/03-review
python3 -B -m unittest discover -s eval -p 'test_*.py'
python3 -B eval/check_focused_v2.py
for root in "$exp/testdata" "$exp/testdata/selective" "$exp/testdata/legacy"; do
  rsi lint -root "$root" || exit 1
done
for split in focused-v2 trace-cases temporal; do
  rsi smoke -tasks "eval/$split" -assert-fixture-unchanged || exit 1
done
for variant in overlay selective strict; do
  go test -race -count=1 -overlay="$exp/$variant.json" ./internal/harness/hooks ./internal/harness/gatetests || exit 1
  go build -overlay="$exp/$variant.json" -o "./bin/rsi-03-$variant" ./cmd/rsi || exit 1
  go build -overlay="$exp/$variant.json" -o "./bin/replay-03-$variant" "./$exp/replay" || exit 1
done
```

以下离线命令使用本机已有的完整评测目录。报告里的 0 和 1 后缀分别表示首稿与最终答案。用 `--scores <新文件>` 导出首稿分数后交给 `rsi calibrate -in <文件>` 可重算 δ。

```sh
for arm in broad selective; do
  for split in focused-v2 trace-cases; do
    python3 -B eval/compare_review.py "runs/rsi03/$arm/$split" --split "$split"
  done
done
for arm in replay selective-replay; do
  python3 -B eval/compare_review.py "runs/rsi03/$arm" --split trace-cases --replay-of runs/m1b/trace-cases
done
python3 -B eval/compare_review.py runs/rsi03/selective/temporal --split temporal
for run in selective/trace-cases selective/focused-v2 selective/temporal selective-replay; do
  ./bin/replay-03-strict -audit "runs/rsi03/$run"
done
```

下面是**会产生网关费用**的单组复测示例。修改 `variant` 和 `split` 选择版本和题集。回放命令另需本机原始合成基线，仅对可信的本地测试数据运行。实验产物、含模型推理的轨迹和二进制均不入库。

```sh
variant=selective
split=trace-cases
run="runs/rsi03/retest-$(date -u +%Y%m%d-%H%M%S)"
mkdir -p "$run"
"./bin/rsi-03-$variant" eval -tasks "eval/$split" -k 3 -concurrency 3 \
  -max-steps 10 -max-tokens 8192 -budget 90000 -policy responses:deepseek-flash \
  -thinking high -out "$run/$split"
python3 -B eval/compare_review.py "$run/$split" --split "$split"
"./bin/replay-03-$variant" -out "$run/replay"
python3 -B eval/compare_review.py "$run/replay" --split trace-cases --replay-of runs/m1b/trace-cases
```

迁移题实测并发为 2，其余新采样并发为 3。回放按历史首稿串行执行。
