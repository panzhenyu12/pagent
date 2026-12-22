# M3f · 逐项复核与输出上限

选用[题单](../m3e/series.md)的第四条序列。第三条的 Batik 登记测试在指定的修订树中未找到，未试跑。第四条的三个项目均无前两轮作答。依据 [Vul4J 历史索引](https://github.com/tuhh-softsec/vul4j/blob/main/dataset/vul4j_dataset.csv) 和[官方复现报告](https://github.com/tuhh-softsec/vul4j#readme) 摘录并匿名化，数据集使用 CC BY 4.0 许可。公开测试文件只核对断言，未运行上游项目。

| 阶段 | 已修订测试 | 判读对象 |
| --- | --- | --- |
| A | [Sling 24](https://github.com/tuhh-softsec/Vul4J/blob/fb2719e8299fadddae62245482de112052a0e08c/bundles/extensions/xss/src/test/java/org/apache/sling/xss/impl/XSSAPIImplTest.java#L640-L691) | 每项字符串分别比较 |
| B | [APOC 61](https://github.com/neo4j-contrib/neo4j-apoc-procedures/blob/45bc09c8bd7f17283e2a7e85ce3f02cb4be4fd1a/src/test/java/apoc/load/XmlTest.java#L349-L360) | 外层类型、根因类型、消息 |
| C | [OpenRefine 64](https://github.com/OpenRefine/OpenRefine/blob/6a0d7d56e4ffb420316ce7849fde881344fbf881/main/tests/server/src/com/google/refine/tests/importers/XmlImporterTests.java#L134-L143) | [规模检查参数顺序](https://github.com/OpenRefine/OpenRefine/blob/6a0d7d56e4ffb420316ce7849fde881344fbf881/main/tests/server/src/com/google/refine/tests/RefineTest.java#L232-L239)、对象存在性、单元格内容 |

观察组合是按断言编写的假设输入。A 假定两个不同的预期字符串，B 用代号表示异常类型和消息，C 用代号代替原单元格文本。只测判读能力，不能将结果当作项目修复率。

## 预设比较

1. A 作答锁定后，用当题的反馈学习 v1。B 独立比较无经验和 v1。只从 v1 轨迹和 B 标准证据产生增量，复查旧规则、新条件和反例。候选词及校验标签预定义，未知项不推断。C 独立比较无经验、v1、v2，不回写。每个条件仅一次作答。
2. 每次解题先一次性选至多六个只读证据编号，每个实际读取的编号计一次工具调用。模型针对每行逐列引用依据，匹配经验字母或标记不适用，检查各列条件，最后给出整行结论。历史版本与修订版证据另列。核对器在作答后独立判定，不补齐遗漏。
3. 整题要求版本、命题、读取、逐列必要引用、适用规则、各列条件、整行结论全部正确，且无截断。内容核验按行计数，记录引用、匹配、条件和结论各自正确的行数。列出汇总结论与分项判断不一致的情况。多行来自同一项目，共享上下文。
4. 在同一份 C-v2 资料上额外跑三次作答。短答与逐项复核各用 350、1,200 两档输出上限。每种答法在两档的输入摘要必须相同。短答仅要求版本、命题、总引用和各行结论。跨答法只比较行结论、输出量和截断，不拿不同难度的整题分数比较。模型、思考档位和资料均相同。四种输入在读取留出答案前冻结，主实验的 C-v2 作答复用一次，不重复收取读取成本。
5. [配置](replay-config.json) 沿用本地 Chat 模型，关闭扩展思考以控制变量。共六次解题、两次学习、三次额外作答，最多 17 次请求。总上限 20,000 Token，另设 60,000 加权单位。按实际回执计费，不重复计算推理，不追加择优采样。不能用它判断开启思考的效果。

## 开封后的一次独立诊断

主实验已结束。v1 的正例提议混入一个反例，整条被拒。C 三组也都漏读。因此另做一次诊断，保留主实验全部结果，不能用这批作答替换原配对比较。先固定以下差异。

- 只在原导师已经提交的正例中删去与 A、B 登记事实矛盾的项。不得补入未提交的正例或改选反例。仍须通过原有完整校验。两版按原有顺序合并，未重新运行 B。
- C 全部八张证据（含干扰项）共读一次，三个独立请求各用同一份材料。提示、评分器和 1,200 输出上限与主实验逐项复核组一致。主实验的 17 次请求已消耗 7,090 Token。补充仅三次作答，累计仍限定 20,000 Token，单独报告。此处同时改变资料覆盖和规则过滤，不能归因给单一改动。
