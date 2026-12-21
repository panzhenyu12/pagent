"""RSI 03 transfer probes, generated independently of any session or model output."""
from contextlib import closing
from hashlib import sha256
import json
from random import Random
import sqlite3

from build_focused_v2 import ROOT, table


def build(root):
    tasks = root / "temporal"
    tasks.mkdir(exist_ok=True)
    # Different domains, keys, numeric ordering and event vocabularies.
    cases = [
        ("dispatch-pending", "parcel", "dispatch", "deliver", "scan", "last",
         "找出最后一次 dispatch 后没有 deliver 的包裹，列出该次 dispatch 的时间戳。"),
        ("alert-acked", "alert", "fire", "ack", "note", "first",
         "找出首次 fire 后有 ack 的告警，列出首次 fire 的时间戳。即使之后再次 fire 也保留首次时间。"),
        ("batch-final", "batch", "reject", "accept", "inspect", "final",
         "每组只取最终时间戳最大的记录，再筛出该行状态为 reject 的批次，列出最终时间戳。"),
    ]
    for seed, (task, key, a, b, c, mode, question) in enumerate(cases, 601):
        rng = Random(seed)
        rows, result = [], []
        # Repeated target, irrelevant tail, prior recovery and no target.
        patterns = [[a,c,c], [a,b,a,c], [b,a,c], [a,a,b], [c,b], [b,c,a],
                    [a,c,a,b], [a,b,c,a], [c,a,b,c], [c,a,a]]
        rng.shuffle(patterns)
        for i, seq in enumerate(patterns):
            group = f"{key[0]}{i:02d}"
            times = sorted(rng.sample(range(1, 115), len(seq)))
            rows.extend((group, ts, status) for ts, status in zip(times, seq))
            if a not in seq:
                continue
            pos = seq.index(a) if mode == "first" else len(seq) - 1 - seq[::-1].index(a)
            if (mode == "first" and b in seq[pos+1:]) or (mode == "last" and b not in seq[pos+1:]) or (
                    mode == "final" and seq[-1] == a):
                result.append(f"{group}:{times[pos]}")
        # Independent SQL cross-check with a correlated suffix predicate.
        with closing(sqlite3.connect(":memory:")) as db:
            db.execute("create table t(k text, ts int, status text)")
            db.executemany("insert into t values(?,?,?)", rows)
            sql = {
                "last": "status=:a and not exists(select 1 from t v where v.k=t.k and v.ts>t.ts and v.status in (:a,:b))",
                "first": """status=:a and not exists(select 1 from t v where v.k=t.k and v.ts<t.ts and v.status=:a)
                    and exists(select 1 from t v where v.k=t.k and v.ts>t.ts and v.status=:b)""",
                "final": "status=:a and ts=(select max(ts) from t v where v.k=t.k)",
            }[mode]
            check = db.execute("select k||':'||ts from t where " + sql + " order by k", {"a": a, "b": b})
            if not result or result != [r[0] for r in check]:
                raise ValueError(task)
        data = table(f"{key} ts status", rows, rng).encode()
        path = root / "fixtures" / task
        path.mkdir(parents=True, exist_ok=True)
        (path / "log.csv").write_bytes(data)
        spec = {
            "id": task, "tags": ["temporal-transfer"], "read_only": True, "timeout_sec": 150, "diagnostic": True,
            "prompt": f"读取 log.csv。按 {key} 分组，每组记录按 ts 数值升序处理。只考虑至少一次 {a} 的组。"
                      + question + f"按 {key} 升序输出 {key}:ts，英文逗号分隔，只输出一行，无空格或说明。",
            "fixture_dir": "../fixtures/" + task,
            "fixture_hash": sha256(f"F log.csv {len(data)}\n".encode()+data+b"\n").hexdigest(),
            "grader": {"kind": "regex", "answer_regex": [r"^\s*" + ",".join(result) + r"\s*$"]},
        }
        (tasks / (task + ".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    build(ROOT)
