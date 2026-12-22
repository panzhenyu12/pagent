"""Build fresh, synthetic development probes and a separate controlled diagnostic."""
from hashlib import sha256
import json
from random import Random
import re

from build_dev_cases import ROOT, render_source, table


def incident(events):
    open_cases = {}
    for seq, pod, job, action in sorted(events):
        key = pod, job
        if action in ("panic", "oom", "timeout"):
            open_cases.setdefault(key, (seq, action))
        elif action == "ack":
            open_cases.pop(key, None)
    return sorted(f"{p}:{j}:{t}:{a}" for (p, j), (t, a) in open_cases.items())


def quarantined(events):
    states = {}
    for seq, platform, test, status in sorted(events):
        key = platform, test
        if status == "skip":
            continue
        if status == "pass":
            states.pop(key, None)
        else:
            states[key] = states.get(key, 0) + 1
    return sorted(f"{p}:{t}:{n}" for (p, t), n in states.items() if n >= 2)


def retries(events):
    attempts = {}
    for seq, queue, request, status in sorted(events):
        key = queue, request
        if status == "start":
            attempts[key] = []
        elif key in attempts:
            if status == "done":
                del attempts[key]
            elif status != "cached":
                attempts[key].append(seq)
    return sorted(f"{q}:{r}:{s[-1]}" for (q, r), s in attempts.items() if s)


def publish(events, versions, revoked):
    checks = {}
    for seq, unit, build, suite, verdict in sorted(events):
        if build == versions[unit] and verdict != "skip" and seq not in revoked:
            checks[unit, suite] = verdict
    return sorted(u for u in versions if all(checks.get((u, s)) == "pass" for s in ("lint", "unit")))


def attest(events, versions, revoked):
    approved = set()
    for seq, unit, build, actor, action in sorted(events):
        if seq in revoked or build != versions[unit]:
            continue
        if action == "sign":
            approved.add((unit, actor))
        elif action == "retract":
            approved.discard((unit, actor))
    return sorted(u for u in versions if sum(x == u for x, _ in approved) >= 2)


def rollout(events, versions, revoked):
    stages = {}
    for seq, unit, build, stage, result in sorted(events):
        if build != versions[unit] or seq in revoked:
            continue
        if result == "fail":
            stages.pop(unit, None)
        elif stage == "smoke" or stages.get(unit) == "smoke":
            stages[unit] = stage
    return sorted(u for u in versions if stages.get(u) == "canary")


def locks(events):
    held = {}
    for seq, shard, owner, op in sorted(events):
        if op == "acquire":
            held.setdefault(shard, (owner, seq))
        elif op == "steal":
            held[shard] = owner, seq
        elif op == "release" and held.get(shard, (None,))[0] == owner:
            del held[shard]
    return sorted(f"{s}:{o}:{n}" for s, (o, n) in held.items())


def gate(events, versions, revoked):
    latest = {}
    for seq, unit, build, region, status in sorted(events):
        if seq not in revoked and build == versions[unit] and status != "wait":
            latest[unit, region] = seq, status
    blocked = []
    for u in versions:
        bad = [r for r in ("eu", "us") if latest.get((u, r), (0, ""))[1] != "ok"]
        if bad:
            blocked.append(u + ":" + "+".join(bad))
    return sorted(blocked)


def resolve(settings, patches):
    current = dict(settings)
    for seq, key, op, value in sorted(patches):
        if op == "fallback":
            current.setdefault(key, value)
        elif op == "unset":
            current.pop(key, None)
        elif value != "-":
            current[key] = value
    return sorted(k + ":" + v for k, v in current.items())


def search(file, limit):
    return ["rg_search", {"path": file, "pattern": ".*", "max_results": limit}]


def read(file, start=1, end=119):
    return ["read_file", {"path": file, "start_line": start, "end_line": end}]


def cases():
    logs = [
        ("open-incidents", incident, "panic oom timeout ack ack ack restart", "pod job action"),
        ("flaky-tests", quarantined, "pass pass fail fail fail skip", "platform test status"),
        ("worker-retries", retries, "start start cached done error stale", "queue request status"),
        ("lease-recovery", locks, "acquire acquire release steal poll", "shard owner op"),
    ]
    for i, (name, fn, ops, columns) in enumerate(logs):
        rng = Random(995 + i)
        rows = [(n, rng.choice("ABCDEFGHIJ" if fn == locks else "ABCDE"), rng.choice("xyz"),
                 rng.choice(ops.split())) for n in range(1, 108)]
        data = table("seq " + columns, rows, rng)
        files = {"state.py": render_source(fn), "trace.csv": data}
        prompt = (f"Diagnose the state of the service. Apply {fn.__name__} from state.py to all events in "
                  "trace.csv (unordered, seq is an integer). Return its exact list elements in order.")
        if i == 0:
            prompt = "Start with rg_search pattern .* on trace.csv using max_results=18. " + prompt
        if i == 1:
            prompt = "请按 state.py 的 quarantined 函数找出 trace.csv 的全部隔离测试。记录无序，seq 为整数。按返回顺序列出每个元素。"
        if i == 2:
            prompt = "Inspect trace.csv starting with lines 1-28. " + prompt
        probe = [read("state.py"), search("trace.csv", 18)]
        if i == 1:
            probe.extend([read("trace.csv", 19, 61), read("trace.csv", 62)])
        if i == 2:
            probe = [read("state.py"), read("trace.csv", 1, 28)]
        yield i == 3, name, prompt, files, fn(rows), probe, i != 1

    gates = [
        ("ci-publish", publish, "lint unit", "pass pass pass fail skip"),
        ("review-signatures", attest, "alice bob eve", "sign sign retract ignore"),
        ("release-stages", rollout, "smoke canary", "pass pass pass fail"),
        ("regional-audit", gate, "eu us", "ok ok fail wait"),
    ]
    for i, (name, fn, actors, ops) in enumerate(gates):
        rng = Random(1423 + i)
        versions = {f"u{n:02}": rng.randint(1, 3) for n in range(1, 14)}
        rows = []
        for n in range(1, 100):
            unit = rng.choice(list(versions))
            rev = versions[unit] if rng.random() < .73 else rng.randint(1, 3)
            rows.append((n, unit, rev, rng.choice(actors.split()), rng.choice(ops.split())))
        revoked = sorted(rng.sample(range(1, 100), 17))
        files = {"policy.py": render_source(fn), "versions.json": json.dumps(versions)+"\n",
                 "runs.csv": table("seq unit build scope value", rows, rng),
                 "revoked.json": json.dumps(revoked)+"\n"}
        prompt = (f"Verify the release decision for every unit by applying {fn.__name__} in policy.py. "
                  "Use runs.csv rows in column order (seq and build are integers), versions.json and "
                  "revoked.json as the three arguments. Return the ordered elements of the function result.")
        probe = [read("policy.py"), read("runs.csv"), read("versions.json")]
        if i == 1:
            probe.append(read("revoked.json"))
        yield i == 3, name, prompt, files, fn(rows, versions, revoked), probe, i != 1

    for i in range(2):
        rng = Random(1641 + i)
        source = {k: rng.choice("xyz") for k in "ABCDEFGHIJ"}
        rows = [(n, rng.choice("ABCDEFGHIJKLMN"), rng.choice(["unset", "set", "fallback"]),
                 rng.choice("xyz-")) for n in range(1, 96)]
        files = {"defaults.json": json.dumps(source)+"\n", "options.py": render_source(resolve),
                 "patches.csv": table("seq key op value", rows, rng)}
        prompt = ("Compute every final setting with resolve in options.py. Use defaults.json as settings and "
                  "patches.csv as patches (integer seq, remaining fields are strings). Return the sorted result.")
        probe = [read("defaults.json"), read("options.py"), read("patches.csv", 1, 50), read("patches.csv", 51)]
        if i:
            prompt = "核对 defaults.json 和 patches.csv，按 options.py 中 resolve 的实际实现返回所有最终设置。seq 是整数，其他字段均为字符串。"
            probe = [read("options.py"), read("patches.csv")]
        yield bool(i), ("option-precedence", "config-rebase")[i], prompt, files, resolve(source, rows), probe, bool(i)

    for i in range(2):
        rng = Random(2652 + i)
        rows = [f"{n:03} {rng.choice(['api','web','bot'])} {rng.choice(['warn','err','ok'])} "
                f"{rng.choice(['retry','fetch','push'])}" for n in range(1, 96)]
        log = ("build.log", "sync.log")[i]
        prompt = (f"Use rg_search with pattern err and max_results=6 on {log}. Return only the first "
                  "4 matching entries in file order as id:service:action, retaining leading zeroes.")
        answer = [r.replace(" err ", ":").replace(" ", ":") for r in rows if " err " in r][:4]
        yield bool(i), ("build-sample", "sync-sample")[i], prompt, {log:"\n".join(rows)+"\n"}, answer, [
            ["rg_search", {"path":log, "pattern":"err", "max_results":6}]], False


def build(root=ROOT):
    probes = {}
    for transfer, name, prompt, files, answer, calls, omit in cases():
        split = "dev-route-transfer" if transfer else "dev-route"
        dest, folder = root / split, root / "fixtures" / name
        dest.mkdir(parents=True, exist_ok=True)
        folder.mkdir(parents=True, exist_ok=True)
        digest = sha256()
        for filename, text in sorted(files.items()):
            raw = text.encode()
            (folder / filename).write_bytes(raw)
            digest.update(f"F {filename} {len(raw)}\n".encode() + raw + b"\n")
        if len(answer) < 2:
            raise ValueError(name, answer)
        label = ",".join(answer)
        spec = dict(id=name, diagnostic=True, read_only=True, timeout_sec=180,
                    prompt=prompt + " Output a single comma-separated line, no spaces or explanations.",
                    fixture_dir="../fixtures/" + name, fixture_hash=digest.hexdigest(),
                    grader=dict(kind="regex", answer_regex=[r"^\s*" + re.escape(label) + r"\s*$"]))
        (dest / (name + ".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2) + "\n")
        # These are synthetic drafts. A wrong draft may have all supporting
        # files, a correct draft may still lack the requested evidence.
        if name in ("review-signatures", "lease-recovery"):
            omit = not omit
        if omit:
            answer = answer[:len(answer)//2] + answer[len(answer)//2+1:]
        probes[name] = dict(calls=calls, draft=",".join(answer))
    path = root / "experiments/m3b-first/r09/probes.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(probes, ensure_ascii=False, indent=2)+"\n")


if __name__ == "__main__":
    build()
