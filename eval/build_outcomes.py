"""Generate independent, order-insensitive retry attribution tasks."""
import json
from hashlib import sha256
from random import Random
from build_focused_v2 import ROOT, table

CASES = [
    ("ci-shards", "suite", "shard", "status", "failed", "passed", "stale"),
    ("build-matrix", "target", "arch", "result", "error", "ok", "missing"),
    ("test-reruns", "package", "runner", "state", "red", "green", "wrong"),
    ("tool-recovery", "tool", "resource", "status", "timeout", "ok", "clean"),
    ("deploy-regions", "service", "region", "verdict", "blocked", "ready", "missing"),
    ("mirror-sync", "project", "mirror", "state", "failed", "ok", "stale"),
    ("image-scans", "image", "platform", "result", "unsafe", "clean", "excluded"),
    ("queue-health", "queue", "worker", "status", "down", "up", "clean"),
]


FOLLOWUP = [
    ("runner-images", "runner", "image", "status", "broken", "ready", "missing"),
    ("lint-packages", "module", "check", "result", "error", "ok", "stale"),
    ("test-devices", "caseid", "device", "outcome", "failed", "passed", "excluded"),
    ("cache-health", "cache", "cluster", "state", "cold", "warm", "clean"),
    ("pod-probes", "pod", "probe", "health", "down", "up", "wrong"),
    ("index-refresh", "index", "site", "state", "stale", "current", "missing"),
    ("batch-restarts", "batch", "zone", "status", "stopped", "ok", "stale"),
    ("worker-drains", "worker", "groupid", "result", "busy", "idle", "clean"),
]


LOCATED = [
    ("tool-runs", "action", "host", "state", "deadline", "ok", "stale"),
    ("repo-fetch", "remote", "repository", "result", "timeout", "ok", "wrong"),
    ("check-matrix", "workflow", "variant", "status", "failed", "passed", "missing"),
    ("task-failures", "task", "machine", "outcome", "error", "ok", "clean"),
    ("backup-audit", "database", "replica", "health", "lost", "ready", "excluded"),
    ("suite-agents", "suite", "agent", "state", "broken", "ok", "stale"),
    ("bundle-verification", "bundle", "runtime", "status", "failed", "ok", "missing"),
    ("node-upgrades", "cluster", "node", "result", "failed", "ok", "clean"),
]


def build(root=ROOT, followup=False, located=False):
    probes = {}
    for i, (key, a, b, flag, bad, good, fault) in enumerate(LOCATED if located else FOLLOWUP if followup else CASES):
        rng = Random((159232 if located else 238174 if followup else 765920)+i)
        seq = iter(rng.sample(range(100, 1000), 300))
        rows, expected, faults = [], set(), {}
        # Deliberately reuse both halves of the identity, including successful
        # retries of a different target. Create partial, superseded and valid evidence.
        for x in range(9 if followup else 8):
            for y in range(4):
                attempts = sorted(next(seq) for _ in range((3+i%2) if followup else rng.randrange(3, 6)))
                states = [rng.choice([bad, good, bad]) for _ in attempts]
                states[-1] = bad if (x*4+y+i) % 5 < 2 else good
                for j, (n, state) in enumerate(zip(attempts, states)):
                    scope = "dry" if j < len(states)-1 and rng.randrange(5) == 0 else "live"
                    rows.append((n, f"a{x}", f"b{y}", state, scope))
                    if j == len(states)-1:
                        if state == bad:
                            expected.add(n)
                        else:
                            faults["wrong"] = n
                    elif state == bad and scope == "live":
                        faults["stale"] = n
                if y == 1:
                    n = next(seq)
                    rows.append((n, f"a{x}", f"b{y}", bad, "dry"))
                    faults["excluded"] = n
        draft = expected.copy()
        if fault == "missing":
            draft.remove(min(draft))
        elif fault != "clean":
            draft.add(faults[fault])
        path = a+".csv"
        if i < 4:
            text = table(f"seq {a} {b} {flag} mode", rows, rng)
            prompt = (f"Audit unresolved retries in {path} (unordered, integer seq). Exclude mode=dry before grouping. "
                      f"Take the latest seq per {a}+{b}. Then list all seq where {flag}={bad}. "
                      "Return just the unique sequence numbers in any order, separated by commas or whitespace.")
        else:
            text = table(f"{flag} {b} mode seq {a}", [(s, v, m, n, k) for n, k, v, s, m in rows], rng)
            prompt = (f"复核 {path} 中仍需处理的记录，行无序，seq 为整数。先排除 mode 为 dry 的记录，"
                      f"取每个 {b}+{a} 的最大 seq，再列出全部 {flag}={bad} 的 seq。"
                      "只返回不重复的序号，顺序不限，逗号或空白分隔。")
        if followup:
            prompt += (" No prose, labels, or Markdown." if i < 4 else "不要解释、标题或 Markdown。")
        folder = root/"fixtures"/key
        folder.mkdir(parents=True, exist_ok=True)
        raw = text.encode()
        (folder/path).write_bytes(raw)
        # One occurrence per expected ID plus exact cardinality, no ordering requirement.
        patterns = [r"^\s*[0-9]+(?:[\s,，;；]+[0-9]+){" + str(len(expected)-1) + r"}\s*$"]
        patterns += [rf"\b{n}\b" for n in sorted(expected)]
        spec = dict(id=key, diagnostic=True, read_only=True, timeout_sec=240, prompt=prompt,
                    fixture_dir="../fixtures/"+key,
                    fixture_hash=sha256(f"F {path} {len(raw)}\n".encode()+raw+b"\n").hexdigest(),
                    grader=dict(kind="regex", answer_regex=patterns))
        dest = root/(("dev-located" if located else "dev-retries" if followup else "dev-outcomes") + ("" if i < 4 else "-transfer"))
        dest.mkdir(parents=True, exist_ok=True)
        (dest/(key+".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2)+"\n")
        probes[key] = dict(calls=[["read_file", {"path": path, "end_line": 90}],
                                  ["read_file", {"path": path, "start_line": 91}]], draft=",".join(map(str, sorted(draft))))
    out = root/"experiments/m3-outcomes"/("located-probes.json" if located else "followup-probes.json" if followup else "probes.json")
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(probes, indent=2)+"\n")


if __name__ == "__main__":
    build()
    build(followup=True)
    build(followup=True, located=True)
