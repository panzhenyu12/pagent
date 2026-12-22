"""Generate source-coordinate diagnostics with no real project or session content."""
from hashlib import sha256
import json
from random import Random
import re

from build_focused_v2 import ROOT, table

CASES = [
    ("deploy-label", "service", "release", "mixed"),
    ("lock-owner", "shard", "client", "stale"),
    ("queue-target", "queue", "worker", "clean"),
    ("api-pin", "route", "cluster", "missing"),
    ("worker-host", "worker", "machine", "mixed"),
    ("topic-leader", "topic", "node", "stale"),
    ("branch-tag", "branch", "tag", "clean"),
    ("pool-zone", "pool", "zone", "missing"),
]


def build(root=ROOT):
    probes = {}
    for i, (key, group, value, fault) in enumerate(CASES):
        rng = Random(73194+i)
        rows = [(n, f"k{rng.randrange(13):02}", f"v{rng.randrange(9)}", rng.choice(["up", "down", "hold"]))
                for n in rng.sample(range(100, 1000), 115)]
        filtered = i in (2, 3, 6, 7)
        reverse = i in (0, 2, 5, 7)
        def item(r):
            n, g, v, _ = r
            return f"{v}:{g}:{n}" if reverse else f"{g}:{v}:{n}"
        by_key = {}
        for row in sorted(rows):
            if not filtered or row[-1] != "hold":
                by_key.setdefault(row[1], []).append(row)
        chosen = [values[-1] for _, values in sorted(by_key.items())]
        draft = chosen[:]
        n, g, v, status = chosen[0]
        if fault == "mixed":
            draft[0] = n, g, "v"+str((int(v[1])+1) % 9), status
        if fault == "stale":
            draft[0] = by_key[g][-2]
        if fault == "missing":
            draft.pop()
        answer = ",".join(sorted(map(item, chosen)))
        path = group + ".csv"
        columns = f"seq {group} {value} state"
        if i >= 4:
            columns = f"{value} state seq {group}"
            rows = [(v, s, n, g) for n, g, v, s in rows]
        raw = table(columns, rows, rng).encode()
        folder = root / "fixtures" / key
        folder.mkdir(parents=True, exist_ok=True)
        (folder / path).write_bytes(raw)
        digest = sha256(f"F {path} {len(raw)}\n".encode()+raw+b"\n").hexdigest()
        fmt = f"{value}:{group}:seq" if reverse else f"{group}:{value}:seq"
        condition = "exclude hold rows before grouping" if filtered else "all rows eligible"
        prompt = (f"Audit the current deployment from {path} (unordered, integer seq, {condition}). "
                  f"Select the latest seq per {group}. Return every selected row in format {fmt}. "
                  "Sort the formatted strings lexicographically. One comma-separated line only, no spaces.")
        if i >= 4:
            condition = "先排除 state 为 hold 的记录" if filtered else "全部行参与"
            prompt = (f"核对 {path} 里的当前分配。记录无序，seq 为整数。{condition}，取每个 {group} 的最大 seq 所在行。"
                      f"输出全部结果，格式 {fmt}，按格式化后的字符串字典序升序，用英文逗号分隔。只输出一行，不加空格或说明。")
        spec = dict(id=key, diagnostic=True, read_only=True, timeout_sec=180, prompt=prompt,
                    fixture_dir="../fixtures/"+key, fixture_hash=digest,
                    grader=dict(kind="regex", answer_regex=[r"^\s*"+re.escape(answer)+r"\s*$"]))
        dest = root / ("dev-conflict" if i < 4 else "dev-conflict-transfer")
        dest.mkdir(parents=True, exist_ok=True)
        (dest / (key+".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2)+"\n")
        probes[key] = dict(calls=[["read_file", {"path": path}]], draft=",".join(sorted(map(item, draft))))
    out = root / "experiments/m3c/probes.json"
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(probes, indent=2)+"\n")


if __name__ == "__main__":
    build()
