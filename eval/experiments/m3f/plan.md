# 三项目回归证据判读 · 预先约定

取[第一条序列](../m3e/series.md)，保持 A、B、C 顺序。每题的修订前后判断来自 [Vul4J 索引](https://github.com/tuhh-softsec/vul4j/blob/main/dataset/vul4j_dataset.csv) 及[上游复现报告](https://github.com/tuhh-softsec/vul4j#readme)（CC BY 4.0，已摘录、翻译和匿名化）。原始测试只核对控制流、断言和文件哈希。未下载项目依赖，未运行 Java 测试。

| 阶段 | 已修订版本中的测试 | 关注点 |
| --- | --- | --- |
| A | [plexus-archiver 41](https://github.com/codehaus-plexus/plexus-archiver/blob/58bc24e465c0842981692adbf6d75680298989de/src/test/java/org/codehaus/plexus/archiver/zip/ZipUnArchiverTest.java#L193-L215) | 捕获异常后检查消息前缀 |
| B | [zt-zip 79](https://github.com/zeroturnaround/zt-zip/blob/759b72f33bc8f4d69f84f09fcb7f010ad45d6fff/src/test/java/org/zeroturnaround/zip/DirectoryTraversalMaliciousTest.java#L36-L60) | 两个入口，库内同名异常，捕获后断言常量 |
| C | [rdf4j 43](https://github.com/eclipse/rdf4j/blob/df15a4d7a8f2789c043b27c9eafe1b30316cfa79/util/src/test/java/org/eclipse/rdf4j/common/io/ZipUtilTest.java#L50-L68) | 异常继承、消息前缀和断言范围 |

[面板](panel.json) 的观察序列和范围命题是为本实验编写的假设输入，不是上游执行日志。依据上述断言计算每个观察是否满足全部入口。旧版与修订版的真实标识、项目名、来源、答案、其他组作答不进入解题上下文，只有匿名版本代号和按需选取的卡片可见。源码哈希绑定入口顺序。学习两次，解题六次。

- A 无经验，核验结果后提炼 v1。B 分别用无经验和 v1，锁定后仅用 v1 的轨迹和 B 标准结果修订为 v2。允许原样保留。C 固定三组，无经验、v1、v2 同批完成，每组独立请求且不再学习。
- 每次先一次性选择至多五个只读证据编号，再根据返回内容作答。每个编号调用一次控制器的 read_section，重复和无效选择也计次。记录取齐关键证据的最早序号。模型请求与证据读取分开统计。
- 单题通过要求两版本判定、全部假设观察、范围判断、证据集合均正确，且未截断。引用必须恰好覆盖全部必要资料。主要比较只用 C 的三组。B 检查首次应用，A 不算作跨项目迁移。观察项共用一次作答，不作为独立样本。
- 仅运行 [配置](replay-config.json) 指定的一轮，最多 14 次请求。模型随配置，低思考，求解与提炼每请求最多输出 800 和 900 Token。每批按输入字节、消息余量和最大输出预留，总预算 24,000 Token，另设 60,000 加权单位。按提供方回执统计，推理不重复相加，提炼另列。无追加采样或择优。

## C 开封前的预算修订

首批 8 次请求中 6 次输出触顶，无法产生 v2，未发送任何 C 请求。封存整批回执，不用于生成后续经验。证据、评分、模型选择方式不变，统一关闭扩展思考，正式一轮仍为 14 次请求，输出上限调为 350 和 430。计入首批后最多 22 次请求，两批共用 24,000 Token 限额。若同一阶段读请求全部无正文则提前停。两批分列，正式阶段不补采。

关闭思考后，Responses 首个请求仍有 350 个推理 Token 且无正文。按规则立即停止，另记 515 Token。切到配置中的 Chat 通道，解析到同一模型，使用相同的 off 和输出上限。这次只增加一个未完成的读取请求，累计上限 23 次，Token 上限不变。C 仍未开封。
