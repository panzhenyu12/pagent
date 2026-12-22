"""M3c independent eligibility and latest-record checks."""
from hashlib import sha256
import json
from random import Random
import re
from build_focused_v2 import ROOT, table

CASES = [
    ("node-pool", "node", "pool", "status", "retired", "stale"),
    ("registry-tenant", "registry", "tenant", "phase", "pending", "missing"),
    ("job-zone", "job", "zone", "stage", "test", "excluded"),
    ("hub-route", "hub", "route", "flag", "draft", "clean"),
    ("image-arch", "image", "arch", "state", "hold", "stale"),
    ("service-mirror", "service", "mirror", "stage", "trial", "excluded"),
    ("ring-owner", "ring", "owner", "phase", "queued", "missing"),
    ("region-runner", "region", "runner", "status", "inactive", "clean"),
]


def build(root=ROOT):
    probes = {}
    for i, (key, group, field, status, ignored, fault) in enumerate(CASES):
        rng = Random(433120+i)
        reverse = i % 3 != 1
        fmt = f"{field}:{group}:seq" if reverse else f"{group}:{field}:seq"
        names = [f"g{n:02}" for n in range(16)]
        rows = [(n, names[j % 16], f"v{rng.randrange(8)}",
                 ignored if j < 16 or j % 16 == 15 else rng.choice(["live", "ready", ignored]))
                for j, n in enumerate(rng.sample(range(120, 980), 114))]
        groups = {k: sorted(r for r in rows if r[1] == k and r[-1] != ignored) for k in names}
        winners = {k: events[-1] for k, events in groups.items() if events}

        def render(selected):
            return ",".join(sorted(f"{v}:{k}:{n}" if reverse else f"{k}:{v}:{n}"
                                   for n, k, v, _ in selected.values()))

        draft = winners.copy()
        target = next(k for k in names if len(groups[k]) >= 2)
        if fault == "stale":
            draft[target] = groups[target][-2]
        elif fault == "missing":
            del draft[target]
        elif fault == "excluded":
            draft[target] = next(r for r in rows if r[1] == target and r[-1] == ignored)
        path = field+".csv"
        if i < 4:
            text = table(f"seq {field} {group} {status}", [(n, v, k, s) for n, k, v, s in rows], rng)
            prompt = (f"Audit {path} (unordered, integer seq). Exclude {status}={ignored} before grouping. "
                      f"Select the latest seq per {group}. Return every selected row in format {fmt}. "
                      "Sort the formatted strings lexicographically. One comma-separated line only, no spaces.")
        else:
            text = table(f"{status} {group} seq {field}", [(s, k, n, v) for n, k, v, s in rows], rng)
            prompt = (f"核对 {path} 的分配结果，记录无序，seq 为整数。先排除 {status} 为 {ignored} 的记录，取每个 {group} 的最大 seq 所在行。"
                      f"输出全部结果，格式 {fmt}，按格式化后的字符串字典序升序，用英文逗号分隔。只输出一行，不加空格或说明。")
        folder = root / "fixtures" / key
        folder.mkdir(parents=True, exist_ok=True)
        raw = text.encode()
        (folder/path).write_bytes(raw)
        spec = dict(id=key, diagnostic=True, read_only=True, timeout_sec=180, prompt=prompt,
                    fixture_dir="../fixtures/"+key,
                    fixture_hash=sha256(f"F {path} {len(raw)}\n".encode()+raw+b"\n").hexdigest(),
                    grader=dict(kind="regex", answer_regex=[r"^\s*"+re.escape(render(winners))+r"\s*$"]))
        dest = root/("dev-filter" if i < 4 else "dev-filter-transfer")
        dest.mkdir(parents=True, exist_ok=True)
        (dest/(key+".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2)+"\n")
        probes[key] = dict(calls=[["read_file", {"path": path}]], draft=render(draft))
    out = root/"experiments/m3-close/probes.json"
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(probes, indent=2)+"\n")


if __name__ == "__main__":
    build()
