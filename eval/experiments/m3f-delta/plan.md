# M3f 增量修订 · 预先约定

沿用[三项目方案](../m3e/series.md)的第二条序列。原始标签取自 [Vul4J 历史索引](https://github.com/tuhh-softsec/vul4j/blob/main/dataset/vul4j_dataset.csv) 和[上游的复现记录](https://github.com/tuhh-softsec/vul4j#readme)，按 CC BY 4.0 摘录和匿名化。只读已修订测试的断言。版本代号、命题与观察组合为本实验编写，不代表实测日志。没有运行上游项目。

| 阶段 | 公开测试 | 判读范围 |
| --- | --- | --- |
| A | [Spring 69](https://github.com/spring-projects/spring-framework/blob/e2d6e709c3c65a4951eb096843ee75d5200cfcad/spring-webmvc/src/test/java/org/springframework/web/servlet/ResourceServletTests.java#L32-L45) | 三个方法各有预期异常 |
| B | [Retrofit 76](https://github.com/square/retrofit/blob/b9a7f6ad72073ddd40254c0058710e87a073047d/retrofit/src/test/java/retrofit2/RequestFactoryTest.java#L881-L961) | 三个方法均有[辅助检查](https://github.com/square/retrofit/blob/b9a7f6ad72073ddd40254c0058710e87a073047d/retrofit/src/test/java/retrofit2/RequestFactoryTest.java#L2869-L2875)和返回值比较 |
| C | [JSPWiki 18](https://github.com/apache/jspwiki/blob/88d89d6523802c044cfcb7930cba40d8eeb21da2/jspwiki-main/src/test/java/org/apache/wiki/WikiServletTest.java#L33-L60) | 两个方法分别比较不同的预期字符串 |

## 先学习再修订

- A 做完才把作答、当题证据和核验结果给导师。导师从已观察的条件及候选词中选择可接受的观察和一个反例。校验器事先登记各条件的正反例，要求通过集合完整，反例有效。经验只能引用已登记的词，避免传入版本代号或答案。这里只检验受约束的提炼。
- B 同时做无经验和 v1。只从 B 的 v1 轨迹及核验结果追加经验。旧规则和旧反例原样保留。重复、矛盾、无证据、不完整提议不得覆盖旧条目。不认识的观察不做推断。保留原有判断的证据包括逐条正反例复查和 A 的五组组合重放，未覆盖之处记 `?`。重放不调用模型。
- C 只做一次无经验、v1 和 v2 各自独立的配对对照，三组看到相同目录和评分规则。C 不参与任何修订。不得把 C 的多个观察当作独立项目。没有同题全文重写组，不据此推断比上一轮策略更优。

## 计分和预算

一次解题由一次选资料和一次作答组成。每个实际读取的匿名证据编号计一次工具调用，每题最多六次。题面明确两版本为字符串，允许将单元素列表及 Y/N 列表等价展开。要求版本、整组观察序列、命题和必要引用集合全部正确且输出完整，才计该题通过。观察正确数用作辅助指标。编号和核对结果见[证据摘要](deck.json)，角色分配和原文件哈希见[面板](panel.json)。

沿用上轮正式 [Chat 配置方式](replay-config.json)，模型由环境解析，关闭扩展思考。总共六次解题和两次学习，最多 14 个请求，16,000 Token 与 40,000 加权单位上限。每批预留输入字节、额外消息余量和最大输出。费用以实际回执为准，推理不重复计费。只跑一次，不追加采样。
