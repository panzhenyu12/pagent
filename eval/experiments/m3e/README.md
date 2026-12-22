# M3e · 同一个开发任务，三种经验输入

[两题结果](pilot.md) · [预设方案](plan.md) · [核验卡](reference.json) · [历史选源](sources.json) · [跨项目连续学习题单](series.md)

默认只运行 [两题样本](sample.json)。完整面板保留供离线选源核验。若要更换样本，先修改清单，在新工作副本运行。运行中创建 runs/vibe/STOP 可阻止继续调度解题，已开始的会话仍会完成。

## 复现

从 pagent 仓库根目录执行，使用 Python 3.11 以上、pyarrow、huggingface_hub、Go 和 Docker。准备足够的 Linux amd64 磁盘空间。只在信任上游并可运行临时容器的隔离环境进行。运行会下载公开资料，将公开问题、历史摘要、模型生成的操作和容器回显发送给本地配置指定的模型服务，并产生调用费用。每批使用独立的 runs/vibe 与 runs/stream/vibe-extraction 目录，换配置时使用新工作副本。重复运行会核对已保存结果，已开始但未写完收据的付费任务需要先审计。

```sh
mkdir -p bin runs/vibe
go build -o bin/rsi ./cmd/rsi
cp bin/rsi bin/rsi-vibe
git clone --filter=blob:none --sparse https://github.com/AlibabaResearch/DAMO-ConvAI.git runs/vibe/upstream
git -C runs/vibe/upstream sparse-checkout set VibeMemBench
git -C runs/vibe/upstream checkout --detach faf754671f5b850e1b4d1ff870db37a6a2480df6
python3 -B eval/vibe_data.py --download
python3 -B -c 'import sys; sys.path.insert(0,"eval"); from vibe_data import panel,selection; t=panel(); print("\n".join(t[i]["image_name"] for i in sorted(selection(t))))' > runs/vibe/images
while read -r image; do docker pull --platform linux/amd64 "$image" || exit 1; done < runs/vibe/images
python3 -B eval/vibe_data.py --extract
python3 -B eval/vibe_data.py --verify
python3 -B eval/vibe_run.py
python3 -B eval/vibe_grade.py
python3 -B eval/vibe_report.py --collect
```

数据源为 [VibeMemBench 固定版本](https://huggingface.co/datasets/Tongyi-ConvAI/VibeMemBench/tree/11164976b4f920cdb0d0cd570ca572e49acea1e8) 和[评分程序](https://github.com/AlibabaResearch/DAMO-ConvAI/tree/faf754671f5b850e1b4d1ff870db37a6a2480df6/VibeMemBench/scripts)。解题器每题一条新会话，唯一工具 shell 由 Python 转发到本题无网络、无宿主挂载的容器。每条命令最长 75 秒，返回超长内容时明确提示截断。模型在工作树修改，提交 diff。独立评分器可带 `--watch` 与解题器并行，`--only 1 2` 可限制题号。原始轨迹、隐藏测试、上游补丁和生成的 diff 全部保留在本地。容器使用相同镜像的基线提交，资源限制与上游排行榜不同。

评分器在全新容器中应用补丁和测试，用上游命令、测试解析和测试名规范化，严格比较通过集合。另跑官方参考解验证环境。参考解失配和容器异常单列，空补丁与未修复计失败。成本统计包含失败尝试。总 Token 为未缓存输入、缓存读写和输出之和，推理已包含在输出。加权单位按 1、0.2、1.25、4 计，不代表货币金额。人工审阅时间没有折算。`first_path` 是评分后回看轨迹时首次在命令中写出参考补丁任一完整文件路径的序号。它会漏掉相对路径、搜索命中等情况，不能据此判断已理解问题。

只运行 `python3 -B eval/test_vibe.py` 可离线检查筛选、隔离和统计逻辑。`python3 -B eval/vibe_report.py` 用已保存汇总材料复算，不调用模型。
