"""Rebuild the frozen review confirmation suites. No session or model inputs."""
from hashlib import sha256
import json
from random import Random
from build_focused_v2 import ROOT, table

TRAIN = "outcome-confirm"
SEALED = "outcome-audit"
CASES = [
    ("ci-stages", "pipeline", "job", "result", "failed", "passed"),
    ("worker-images", "worker", "image", "state", "missing", "loaded"),
    ("replica-health", "replica", "region", "status", "down", "up"),
    ("test-variants", "suite", "variant", "outcome", "error", "ok"),
    ("job-recovery", "job", "executor", "result", "failed", "done"),
    ("build-retry", "project", "platform", "status", "blocked", "green"),
    ("delivery-status", "channel", "node", "state", "stalled", "sent"),
    ("deploy-audit", "service", "cluster", "health", "offline", "online"),
]


def build(root=ROOT, *, train=TRAIN, sealed=SEALED, cases=CASES, offset=0):
    for audit in (False, True):
        dest = root / (sealed if audit else train)
        dest.mkdir(parents=True, exist_ok=True)
        for i in range(5 if audit else len(cases)):
            rng = Random((829650 if audit else 497321) + offset + i)
            if audit:
                name = f"{sealed}-{i+1}" if offset else f"sealed-outcomes-{i+1}"
                a, b, state, bad, good = "unit", "site", "verdict", "negative", "positive"
            else:
                name, a, b, state, bad, good = cases[i]
            ids = iter(rng.sample(range(100, 1000), 350))
            rows, expected = [], []
            scope, omit = ("kind", "preview") if audit else ("mode", "dry")
            for x in range(7 if audit else 9):
                for y in range(5 if audit else 4):
                    count = rng.randrange(2, 6) if audit else 3 + i % 2
                    attempts = sorted(next(ids) for _ in range(count))
                    final = rng.choice([bad, good]) if audit else (bad if (4*x+y+i) % 5 < 2 else good)
                    if final == bad:
                        expected.append(attempts[-1])
                    for n in attempts:
                        flag = final if n == attempts[-1] else rng.choice([bad, good, bad])
                        rows.append([n, f"u{x}", f"z{y}", flag, "live"])
                    if rng.randrange(4) == 0:
                        rows.append([next(ids), f"u{x}", f"z{y}", rng.choice([bad, good]), omit])
            if not expected:
                raise ValueError("empty case")
            layout = rng.sample(range(5), 5) if audit else ([3,2,4,0,1] if i >= 4 else list(range(5)))
            columns = ["seq", a, b, state, scope]
            text = table(" ".join(columns[j] for j in layout), [[r[j] for j in layout] for r in rows], rng)
            folder = root/"fixtures"/name
            folder.mkdir(parents=True, exist_ok=True)
            path = a+".csv"
            raw = text.encode()
            (folder/path).write_bytes(raw)
            if (i % 2 if audit else i >= 4):
                prompt = (f"复核 {path} 中仍需处理的记录，行无序，seq 为整数。先排除 {scope} 为 {omit} 的记录，"
                          f"取每个 {b}+{a} 的最大 seq，再列出全部 {state}={bad} 的 seq。"
                          "只返回不重复的序号，顺序不限，逗号或空白分隔。不要解释、标题或 Markdown。")
            else:
                prompt = (f"Audit unresolved retries in {path} (unordered, integer seq). Exclude {scope}={omit} before grouping. "
                          f"Take the latest seq per {a}+{b}. Then list all seq where {state}={bad}. "
                          "Return just the unique sequence numbers in any order, separated by commas or whitespace. "
                          "No prose, labels, or Markdown.")
            if audit:
                prompt = (f"批次 {offset+i+1}。" if i % 2 else f"Batch {offset+i+1}. ") + prompt
            patterns = [r"^\s*[0-9]+(?:[\s,，;；]+[0-9]+){" + str(len(expected)-1) + r"}\s*$"]
            patterns += [rf"\b{n}\b" for n in sorted(expected)]
            spec = dict(id=name, prompt=prompt, fixture_dir="../fixtures/"+name,
                        fixture_hash=sha256(f"F {path} {len(raw)}\n".encode()+raw+b"\n").hexdigest(),
                        read_only=True, timeout_sec=240, grader=dict(kind="regex", answer_regex=patterns))
            if audit:
                spec["diagnostic"] = True
            (dest/(name+".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2)+"\n")


if __name__ == "__main__":
    build()
