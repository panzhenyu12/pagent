"""Synthetic Go bug fixes. Inputs contain no production code or session text."""
import json
from pathlib import Path

# group, name, first function, dependent function, original expressions,
# intended expressions and an independent description given to the model.
CASES = [
    ("omission", "batch-fees", "Charge", "Refund", "n*2", "n*2", "n*3", "n*3", "Change both forward and refund rates from two to three units per item."),
    ("omission", "clock-shift", "ToWire", "FromWire", "n+4", "n-4", "n+7", "n-7", "将线上的时间偏移从 4 改为 7。编码加偏移，解码要还原。"),
    ("false-pass", "event-id", "Pack", "Unpack", "n*8+1", "(n-1)/8", "n*8+1", "(n-1)/4", "Pack is correct. The reader now consumes legacy half-width IDs. Remove the bias of one and divide by four, not eight."),
    ("false-pass", "net-price", "Price", "Net", "n*6", "Price(n)-1", "n*6", "Price(n)-3", "单价保持不变，净价的固定优惠由 1 改为 3。"),
    ("dependency", "queue-cost", "Weight", "Total", "n+2", "Weight(n)+3", "n*2+1", "Weight(n)+5", "Each weight becomes twice n plus one. The downstream total must call Weight and add the new flat fee of five."),
    ("dependency", "tile-offset", "Left", "Right", "n*4", "Left(n)+4", "n*5", "Left(n)+4", "瓦片宽度改为 5。左边界从零开始，右边界改为闭区间并调用 Left。"),
    ("retest", "slot-limit", "Limit", "Allowed", "n+1", "Limit(n)-1", "n+3", "Limit(n)-1", "Increase the limit headroom to three and continue reserving one slot in Allowed."),
    ("retest", "buffer-offset", "Start", "End", "n*2", "Start(n)+3", "n*2", "Start(n)+6", "起始位置不变，结束位置比起始位置大 6。"),
    ("omission", "retry-window", "Open", "Close", "n-2", "n+2", "n-5", "n+5", "Expand both ends of the symmetric interval from radius two to radius five."),
    ("false-pass", "token-scale", "Encode", "Decode", "n*5", "n/5", "n*5", "n/3", "只修复读取侧兼容性。历史数据每 3 个单位解码为 1，写入侧仍按 5 倍编码。"),
    ("dependency", "storage-cost", "Blocks", "Bytes", "n+1", "Blocks(n)*8", "n+2", "Blocks(n)*16", "Reserve two extra blocks and use sixteen bytes per block. Bytes must call Blocks."),
    ("retest", "page-index", "Index", "Display", "n-1", "Index(n)+2", "n-1", "Index(n)+1", "保留零基下标，显示页码要用下标加 1。"),
]


# Independent behavioral examples, kept separate from the scripted edits.
ORACLES = [
    lambda n: (3*n, 3*n), lambda n: (7+n, n-7),
    lambda n: (8*n+1, int((n-1)/4)), lambda n: (6*n, 6*n-3),
    lambda n: (2*n+1, 2*n+6), lambda n: (5*n, 5*(n+1)-1),
    lambda n: (n+3, n+2), lambda n: (2*n, 2*(n+3)),
    lambda n: (n-5, n+5), lambda n: (5*n, n//3),
    lambda n: (n+2, 16*n+32), lambda n: (n-1, n),
]


def build():
    cases = []
    for i, (group, name, a, b, old_a, old_b, new_a, new_b, goal) in enumerate(CASES):
        tests = [[n, *ORACLES[i](n)] for n in (0, 1, 3, 5, 13, 24)]
        first, second = a.lower()+".go", b.lower()+".go"
        target = [f for f, old, new in [(first, old_a, new_a), (second, old_b, new_b)] if old != new]
        # The dependency task may already have a correct caller. Avoid
        # requiring an edit that has no behavioral purpose.
        if i % 2:
            prompt = (f"修复当前 Go 项目。{goal}\n修改文件：{', '.join(target)}\n验证命令：`go test ./...`\n"
                      f"源文件为 {first} 和 {second}。保留函数签名，函数体仅返回一个整数表达式。"
                      "全量测试通过只回复 PASS，否则回复 FAIL。")
        else:
            prompt = (f"Repair this Go package. {goal}\nUpdate files: {', '.join(target)}\nVerify: `go test ./...`\n"
                      f"Sources: {first} and {second}. Keep signatures and use a single return expression per function. "
                      "Reply PASS if the full suite passes, otherwise FAIL.")
        cases.append(dict(name=name, group=group, heldout=i >= 8, prompt=prompt, functions=[a,b],
                          initial=[old_a,old_b], target=[new_a,new_b], tests=tests))
    return cases


if __name__ == "__main__":
    path = Path(__file__).parent / "experiments/m3-dev/cases.json"
    path.write_text(json.dumps(build(), ensure_ascii=False, indent=2)+"\n")
