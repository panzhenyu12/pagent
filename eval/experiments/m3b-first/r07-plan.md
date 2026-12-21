# M3b 第 7 轮预设方案

检验已冻结的第 6 轮 Skill 正文能否改善新任务。使用相同的已晋级系统提示、技能名称、说明、位置和工具。将一份技能全文放入每个任务的系统提示，关闭按需读取。每一步核对提示和工具定义的 SHA-256。不给出任务答案或反馈，不调用导师，不改训练账本，不参与晋级。

- A 是初始模板，B 是第 6 轮原始候选。保持原文，在看结果前冻结题目和答案。主指标是四道全新任务 skill-fresh 的通过率变化。原迁移集 skill-transfer 与上轮追加的 skill-stress 单列复测。
- 每个区组每道题各独立采样一次 A 和 B，按 AB、BA 交替，配置的 k 表示每种顺序的次数。此次 k 为 3，共六个区组、十道题、120 次评测。各次调用使用独立会话，服务端缓存与采样随机性仍可能影响结果。
- 分别报告各题、区组、先后顺序和各套题的通过率、总 Token 与加权用量。全体合计仅描述开销和整体变化。若新题在两种顺序下均净改善、删去任一道新题后仍净改善，且两套复测均无净回退，才称为方向稳定。另报按任务汇总的差值及小样本局限。此标准用于探索，不能证明统计显著性。
- 保持任务预算与模型设置相同。未完成、基础设施错误和协议偏差须单列，不能静默删掉或用额外采样替换失败。通过以冻结的正则判分为准。计费使用项目权重，思考已计入输出。

```sh
go build -o ./bin/rsi ./cmd/rsi
./bin/rsi skill-pair -config rsi.json -control eval/skill-seeds/record-reconciliation/SKILL.md -candidate eval/experiments/m3b-first/r06/record-reconciliation/SKILL.md -prompt eval/experiments/m3b-first/incumbent.md -splits skill-fresh,skill-transfer,skill-stress -out runs/m3b-first/stability/r07
```
