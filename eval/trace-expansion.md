# 专项扩题与会话分析

2026-12-21 · DeepSeek Flash · Responses · high · Harness `4f890ad7`

**本轮最稳定的错误是把最后一次调用当成最后一次符合条件的调用。** `tool-validation` 在三次试验中都只错了这一个字段。可优先用它验证条件筛选和时间排序的先后顺序。

## 会话来源

以下是首次扩题时的记录。[第 8 轮复查](../docs/M3b-round-8.md) 新增 `rsi analyze -all-workspaces`，在其他工作区找到一份真实 pagent 会话。两次统计的时间和范围不同。

本机 pagent 默认会话目录没有日常日志，当前工作区 `rsi analyze` 返回 0 个会话。本轮分开使用两种信号。

- pagent 本地三份 `/learn` 案例提供重试归因、关停与过期、提交重放三个主题。由此构造 [focused-v2](focused-v2/) 的六道题。主动保存的案例无法推断日常发生频率。
- 在 `~/.modao/agents/pi/sessions` 读到 15 个 Modao Pi 会话。根据其中可分类的重复报错，构造 [trace-cases](trace-cases/) 的三道题。它们测试从合成日志归因和核对恢复状态的能力，不能证明实际连接、鉴权或工具调用已修复。

本地只汇总错误类别和数量。外部评测使用重新生成的数据，未上传原始会话、用户问题、工具参数或返回内容。原专项集、通用集和留出集保持不变。

## Pi 会话中出现的错误

按会话 ID 去重后共有 53 条用户消息。334 次工具结果有 17 次标记为错误（5.1%）。模型有 15 次以错误结束，另有 2 次中止。下表按错误文本关键词分类，同一会话和同一用户轮次内的每类事件分别去重。轮次从一条用户消息开始，到下一条之前结束。

| 信号 | 事件数 | 涉及会话 | 涉及轮次 |
|---|---:|---:|---:|
| 模型请求出现 fetch failed | 8 | 1 | 2 |
| 工具校验失败 | 5 | 2 | 3 |
| 模型请求出现 401 | 3 | 2 | 3 |
| 工具进程退出错误 | 3 | 1 | 2 |
| 模型流式响应失败 | 2 | 1 | 2 |
| 模型请求超时 | 1 | 1 | 1 |
| 模型请求出现 400 | 1 | 1 | 1 |
| 工具超时 | 1 | 1 | 1 |
| 未细分的工具错误 | 8 | 3 | 7 |

8 次 fetch 报错集中在一个会话的两轮里，单看次数会高估影响面。校验失败和 401 均跨两个会话，因此与请求失败一起纳入首批三题。另有 8 次未细分的工具错误，不能把它们视为同一种原因。关键词只能指示症状，重试后可能成功。表中数字不能直接换算成任务失败率或 pagent 的故障排名。

| 工具类别 | 错误数 / 返回总数 | 错误涉及会话 | 错误涉及轮次 |
|---|---:|---:|---:|
| 浏览器工具 | 8/47 | 1 | 5 |
| bash | 5/115 | 2 | 3 |
| mcp | 3/58 | 2 | 3 |
| ctx_execute | 1/7 | 1 | 1 |
| 其余工具 | 0/107 | 0 | 0 |

浏览器工具按名称包含 browser 归类。5 次校验失败中，4 次来自浏览器工具，其中 3 次重复提示检查当前标签页或先导航。另 1 次来自 MCP，明确指向参数无效。合成题将校验错误简化为一种事件，考查后续是否恢复。实际排查浏览器问题时应优先核对页面状态。

## 首次标定

沿用 [RSI 02](calculation-experiment.md) 默认提示，在接入 M2 钩子之前完成。每题跑三次，27 次均有效，无超时、执行错误或基础设施错误。用工具返回的行号与行内容逐条核对，27 次均覆盖全部输入行。以独立 SQL 实现复算了九题的评分答案。

| 题集 | 通过 | 通过率 | 平均原始 Token | 平均加权用量 | 题内噪声阈值 δ |
|---|---:|---:|---:|---:|---:|
| focused-v2 | 14/18 | 77.8% | 20,412 | 30,435 | 23.06 个百分点 |
| trace-cases | 6/9 | 66.7% | 5,593 | 9,674 | 16.67 个百分点 |

原始 Token 合计 417,763，含未缓存输入 85,484、缓存读取 205,184、输出 127,095（含推理）。两组分别消耗 367,424 和 50,339。加权用量按未缓存输入 × 1、缓存读取 × 0.2、缓存写入 × 1.25、输出 × 4 计算。账单以网关为准。

第一组略高于 25%–75% 的目标区间。第二组只有三题，每题三次的结果完全一致，δ 取小样本下限。两组独立报告，均只有一轮，不能据此认定跨轮稳定或 M2 带来了提升。

| 题目 | 通过 | 错误定位 |
|---|---:|---|
| retry-boundary、shutdown-cutoff | 各 3/3 | 本轮全对 |
| retry-origin | 2/3 | quota 少一笔 18 ms，route 多一笔 18 ms |
| expiry-cutoff | 2/3 | a 组数量正确，损失总秒数把 22 算成 7 |
| replay-first | 2/3 | 少了 Y/s22@6，多了 Y/s07@144 |
| replay-last | 2/3 | 少了 Y/s10@120 和 Y/s18@121 |
| connection-bursts、auth-recovery | 各 3/3 | 本轮全对 |
| tool-validation | 0/3 | 三次均将 b/5@2 写成 b/5@4，另十项均正确 |

在 [tool-validation 的合成数据](fixtures/tool-validation/events.csv) 中，b 组第 5 轮按调用序号排序为 `connect → bad_shape → timeout → connect`。第 2 次是最后一次校验失败，后续没有成功，故应保留第 2 次。第 4 次仅是整轮最后一次调用。下一轮可用 [BeforeComplete](../docs/M2.md) 做受控实验，要求按题意核对先筛选再取末项、先取末项再筛选的区别。比较时同时看原题通过率、回归题变化和额外 Token，禁止在钩子中写入题目名称或答案。

## 复测

从 pagent 根目录执行以下本地检查。Pi 命令需要对应的本地日志，其他离线检查不依赖私有数据。

```sh
rsi analyze
rsi analyze -pi-dir "$HOME/.modao/agents/pi/sessions"
python3 -B eval/check_focused_v2.py
for split in focused-v2 trace-cases; do
  rsi smoke -tasks "eval/$split" -assert-fixture-unchanged
done
```

题目和固定数据由 [build_focused_v2.py](build_focused_v2.py) 和 [build_trace_cases.py](build_trace_cases.py) 生成。复测可直接使用仓库中的文件。下列命令调用网关并计费，分别保留两份报告。本次基线来自未提交的工作树，记录中的 Git HEAD 不能单独还原当时的二进制。

```sh
run="runs/m1b/$(date -u +%Y%m%d-%H%M%S)"
for split in focused-v2 trace-cases; do
  out="$run/$split"
  rsi baseline -tasks "eval/$split" -k 3 -concurrency 3 -max-steps 10 \
    -max-tokens 8192 -budget 90000 -out "$out" || exit 1
  rsi calibrate -in "$out/trials.jsonl" -out "$out/recheck.json"
  cmp "$out/calibration.json" "$out/recheck.json" || exit 1
done
```
