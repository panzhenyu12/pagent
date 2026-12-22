# M3c · 经验版本与矛盾触发复核

[第三版独立验证](M3-acceptance.md) 增加分组前过滤和跨页证据核对。通过 20/24，保留固定复核全部 5 次修复，验证后只在隔离日志中演练启停与回滚。以下记录前两版实验。

2026-12-22，两版经验均未通过独立验证，未启用。第二版只复核了 24 份自然首稿中的 3 份，达到通用复核的 19/24，比它少用 49.46% Token。固定加载同一条经验能再修正一次，但会多用 196,397 Token。

## 两轮实测

[预案](../eval/experiments/m3c/plan.md)固定了评测和判定条件。第一版随 `cfa9df2` 冻结，第二版随 `435277b` 冻结。[rsi.json](../rsi.json) 的策略与思考档位从 harness 继承。本次实际解析为 DeepSeek Flash、Responses、high。规则和触发器均不按模型名分支。

每版各有 4 道英文开发题和 4 道中文迁移题，每题采样 3 次，第二版使用全新的题号和输入。迁移题调整了表头、输出列和语言，仍属同一类合成部署状态任务。两批首稿的难度有差异，不能按两批通过率推断版本优劣。命令失败与通过声明的冲突只做了本地测试，没有计入这些只读模型实验。

| 自然组 | 通过 | 纠错 | 改错 | Token | 加权用量 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 第一版首稿 | 21/24 | — | — | 158,248 | 252,986.0 |
| 通用复核 | 23/24 | 2/3 | 0 | 380,409 | 408,105.0 |
| 固定经验 | 22/24 | 1/3 | 0 | 348,917 | 381,830.8 |
| 按矛盾复核 | 21/24 | 0/3 | 0 | 158,248 | 252,986.0 |
| 第二版首稿 | 18/24 | — | — | 164,613 | 293,893.8 |
| 通用复核 | 19/24 | 1/6 | 0 | 385,968 | 434,137.4 |
| 固定经验 | 20/24 | 2/6 | 0 | 391,469 | 432,587.0 |
| 按矛盾复核 | 19/24 | 1/6 | 0 | 195,072 | 310,652.4 |

- 第一版只认完整文件读取和明确失败的命令。自然组没有触发，比固定经验省 54.65% Token，也漏掉了固定组能修复的 `api-pin` 多行输出。把第二版触发器事后应用于原首稿，沿用第一版的续答，共命中两次，修正一次，得到 22/24 和 177,625 Token。这项回放仅用于诊断。
- 第二版三个命中均为错答。修复了 `store-replica` 额外说明，两次 `index-alias` 都未修复。后者按别名取最新值，要求按索引取最新值。另三份漏检都是需要排除特定状态的任务。固定组额外修正了 [revision-label](../eval/fixtures/revision-label/revision.csv)，其中 k05 和 k12 分别应取 589、796，首稿保留了更早的 364、708。另两次 `job-runner` 即使固定复核也未改对。
- 第二版按需与固定在开发集均为 10/12，迁移集为 9/12 和 10/12。按需相对固定节省 50.17% Token、28.19% 加权用量。相对直接交首稿多用 18.50% Token，每次通过的加权用量从 16,327.43 到 16,350.13，增加 0.14%。没有证据证明日常使用会稳定降本增效。

| 受控组 | 触发或复核 | 通过 | 纠错 | 改错 | 复核 Token | 加权用量 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 第一版固定 | 8/8 | 7/8 | 5/6 | 0/2 | 30,767 | 57,993.6 |
| 第一版按需 | 4/8 | 5/8 | 3/6 | 0/2 | 15,206 | 28,280.8 |
| 第二版固定 | 8/8 | 6/8 | 4/6 | 0/2 | 33,946 | 69,307.2 |
| 第二版按需 | 6/8 | 6/8 | 4/6 | 0/2 | 26,764 | 56,934.8 |

每组预置六错两对。第一版跳过两份漏整组的错答。第二版检测到全部六份错误，但仍有两份未改对。触发不等于纠错。纠错率分母为全部错答，改错数只统计对转错。受控组不作为启用证据。

所有复核从同一份首稿和工具证据出发，轮换通用和经验复核顺序。按需命中时使用同一条经验的真实续答，跳过时直接取首稿。为了解漏修，实验仍支付了跳过样本的固定复核成本。表内是采用各策略的用量，未直接相加。实际新调用合计 **1,248,615 Token、1,237,081.2 加权单位**。共享首稿只计一次，受控前缀零用量。未缓存输入、缓存读、缓存写和输出分别按 1、0.2、1.25、4 加权，思考已含在输出中。

## 何时复核

[判断逻辑](../internal/agent/conflict.go)只读本轮工具结果、请求和首稿。对当前启用版本最多追加一次只读 BeforeComplete 复核。首稿已截断或耗尽预算时不追加。旧的 `-review-on-demand` 证据缺口模式保留，不会自动加载本次经验。

- 两版均核对独立的测试或构建通过声明与最近对应命令的非零退出码。没有运行、复合命令或混合描述不足以证明矛盾。
- 第一版检查一次完整读取的单个 CSV、明确的两列加 seq 输出格式和唯一数字序号。比较每条输出与源行，只有请求明确所有行都有效且要求每键最新值，才判定引用旧行。
- 第二版还检查明确要求单行却有换行、整数序号列放错、无过滤全量分组缺键。接受文件级连续带行号的全行搜索结果，不以搜索中找不到某个序号证明该序号不存在。无法解析的复杂查询、跨页拼接和条件过滤仍可能漏检。下一步优先验证显式过滤条件和同键更新顺序。

## 本地经验生命周期

一个受信任的私有 JSONL 文件管理一组版本。每条观察只录入人工提炼的来源标签与摘要，不粘贴密钥、真实会话或原始工具输出。文件以 0600 创建，读写加锁，每次读取重放状态变更。它是个人配置，不能信任外部提供的日志。作用范围和反例供人工审阅，在线条件由上面的触发器实现。

```sh
j="$HOME/.config/pagent/review.jsonl"
rsi experience observe -file "$j" -source handle-table -note '复核把前一次更新的值与本次序号拼接'
rsi experience draft -file "$j" -from 1 -scope '有明确行号和键的输出' -except '过滤条件未知时不推断最新状态' -rule 'Verify each key, value and sequence against the same source row.'
rsi experience show -file "$j"
```

`-from` 引用从 1 起的观察编号。`draft -parents 1` 修订，`draft -parents 1,2` 合并。均需提供新正文、范围和反例，并继承父版的来源和已评测任务编号。`-check-contract` 选择第二版触发器。每次产生新草稿，不覆盖旧版或自动继承验证资格。

```sh
# 在仓库根目录，使用未参与提炼的新题。只有 self-review 调用模型。
mkdir -p runs/personal
rsi experience export -file "$j" -version 1 > runs/personal/rules.json
rsi self-review -config rsi.json -rules runs/personal/rules.json -splits dev-conflict,dev-conflict-transfer -out runs/personal/check
rsi experience verify -file "$j" -version 1 -run runs/personal/check
```

验证从原始轨迹重新计算首稿、触发、评分、使用量及对照。只接受同一规则、同一触发器的完整自然评测。检查来源标签与评测任务 ID 是否重叠，不能识别改名后的语义重复，需人工审阅来源。验证结果包括记录摘要、任务清单与配对指标。缺失批次只报错，不补跑。评测配置或代码变化时使用新输出目录。

只有净修正、无改错、通过数不低于固定经验且降低加权用量，状态才变为 `verified`。否则记为 `rejected`，需修订再验。以下命令展示各状态的独立操作。本轮两个版本都不符合启用条件。

| 操作 | 命令 |
| --- | --- |
| 确认启用已验证版本，替换原活动版本 | `rsi experience enable -file "$j" -version 2 -confirm` |
| 启动时显式加载活动版本 | `pagent -experience "$j"` |
| 停用当前版本 | `rsi experience disable -file "$j" -version 2` |
| 恢复曾经启用且现已停用的版本 | `rsi experience rollback -file "$j" -version 1 -confirm` |

## 复算与实测

运行 `python3 -B eval/replay_m3c.py` 校验[数值快照](../eval/experiments/m3c/results.json)，附加 `--verify-runs` 可核对本机原始轨迹并用 Go 回放触发器。运行 `python3 -B eval/test_m3c.py` 重建合成输入、独立计算答案并测试篡改检测。

以下命令需真实模型，在新目录重测，避免复用其他版本的结果。

```sh
base=eval/experiments/m3c
mkdir -p runs
out=$(mktemp -d ./runs/m3c-repeat-XXXXXXXX)
run_conflict_eval() {
  rule=$1 probes=$2 split=$3
  rsi self-review -config rsi.json -rules "$base/$rule.json" -splits "$split,$split-transfer" -out "$out/$rule"
  rsi self-review -config rsi.json -rules "$base/$rule.json" -splits "$split,$split-transfer" -out "$out/$rule-controlled" -probes "$base/$probes.json"
}
run_conflict_eval rules probes dev-conflict
run_conflict_eval contract confirm dev-contract
```
