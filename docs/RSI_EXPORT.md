# 从会话导出 SFT 和 Step-DPO

`rsi export` 只读本地会话和策展标签，不加载模型配置，不执行工具，不调用 API，也不启动训练。给定相同的文件与选项，按工作区、会话 ID 和事件顺序输出。自动会话默认只扫描当前工作区。

```sh
rsi export -format sft -root . -curated-only -pure-chatml \
  -out training_data/sft.jsonl -stats training_data/sft-stats.json
rsi export -format dpo -in /path/to/session.jsonl \
  -out training_data/steps.jsonl
rsi export -format dpo -all-workspaces -trl \
  -out training_data/preferences.jsonl -stats training_data/dpo-stats.json
```

`-in`、`-root` 和 `-all-workspaces` 互斥。省略 `-out` 时数据写 stdout，省略 `-stats` 时统计写 stderr。指定文件时用新文件名。目录创建权限为 `0700`，文件为 `0600`，完整写入后原子发布，拒绝覆盖任何现有文件。不要用 shell 重定向到原日志。导出目录请放在版本库之外或使用已忽略的 `training_data/`。

## 标签与信任边界

持久化会话的标签存放在 `<learn-dir>/.curation/<workspace-sha256>/<session-id>.jsonl`。`learn-dir` 依次取 `-learn-dir`、`PAGENT_LEARN_DIR`、`$HOME/.config/pagent/skills`。工作区键是解析符号链接后绝对路径的 SHA-256。独立追加并锁定标签文件，不修改原始 JSONL。

| 操作 | label | 含义 |
| --- | --- | --- |
| 确认创建或合并经验且写入成功 | `curated_positive` | 标记产生已采纳改动的原始回合。连续复盘合并后，各贡献回合分别引用同一个 Skill 版本，纯重复和被隔离的改动不新增正向标签 |
| `/learn --feedback NAME helpful` | `feedback_helpful` | 肯定本轮读取的内容版本 |
| `/learn --feedback NAME stale` 或 `misleading` | `feedback_negative` | 从 SFT 排除本轮，保留负面信号 |

每行含 `schema_version`、UTC `ts`、`workspace_hash`、`session_id`、`label`、`turn_start`、`turn_end`、`msg_count`、`digest`。v1 的起止均为同一条 `turn.seq`（闭区间）。从真实用户输入到终态，按规范 JSONL 编码对各 `message` 事件做 SHA-256，包含来源和工具裁决，不计快照、账单或终态副本。导出复算序号、条数和摘要。`skill_name`、`skill_version`（内容修订号）、`verdict`、`note_hash` 按需记录。标签中不保存对话、用户说明或拒绝理由原文。

未确认草稿、回滚、停用、`irrelevant` 不打标。没有保存会话就没有可引用切片。打标失败不撤销已生效的 Skill 或投票。原有自动学习设置仍控制是否另行生成复核提案。`-curated-only` 只选择摘要匹配的正向回合，同轮负反馈优先。标签只表示人给过正向反馈，不能证明每个操作正确。

## 数据形状与过滤规则

- 每个完成的真实用户回合独立导出。跨 `reset`、`compaction` 切段，跳过快照和压缩摘要。缺终态、熔断、取消、截断、最后工具步骤失败、空样本、调用与结果无法按 ID 配平的回合会被丢弃。
- `-strip-scaffolding=true` 默认移除 synthetic、hook、被要求重答的草稿、`read_skill` 及对应分页和结果，清除工具参数顶层 `skill_use`。保留的并行调用按原顺序展开为多个 `role=tool` 消息。关闭该选项也不会导出压缩摘要。
- `-keep-reasoning=true` 默认将日志中已有的 `provider_meta.reasoning_content` 以 `<think>\n...\n</think>\n` 前缀写入助手正文。`-reasoning-format field` 单独写 `reasoning`，`-keep-reasoning=false` 省略该字段内容。缺失时不会补生成。
- SFT 每行含 `messages` 与 `meta.{session_id,curated,model}`。`-pure-chatml` 仅保留 `messages`。工具调用采用 `tool_calls[].function`，`arguments` 为 JSON 字符串。训练端按所用模板设置助手损失掩码，避免监督工具输出。
- Step-DPO 每行含 `prompt`（被拒步骤前的消息列表）、`chosen`、`rejected`（各一条助手消息），以及 `meta.{source,session_id,reason}`。需要会话列表格式时加 `-trl`，两个候选各包一层单元素数组。`hitl_denied` 取人工拒绝后紧接的成功修正，`tool_retry_recovery` 取非超时执行错误后同工具或同一明确文件、URL 目标的成功修正。只配对同轮、动作不同、可明确归因的单调用。排除护栏、自动拒绝和无关成功，原因只写类别。偏好信号来自实际执行结果，不会根据负反馈编造答案。
- 统计包含 `sessions_scanned`、`exported`、`dropped_secret`、`dropped_incomplete`、`dropped_unpaired`、`dropped_empty`、`dropped_negative`、`dropped_uncurated`、`sft_avg_messages`、`sft_avg_chars`（正文、保留的思考和参数的 Unicode 字符数）和 `dpo_sources`。丢弃数以回合为单位，DPO 一轮可有多对。

凭据检测命中即丢弃整轮。规则无法识别所有私有数据，尤其是业务文本、代码和思考内容。导出物仍按私有数据管理。
