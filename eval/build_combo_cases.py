"""Fresh R10 fixtures, independent of agent transcripts and grader output."""
import csv
from hashlib import sha256
import json
from random import Random
import re

from build_dev_cases import ROOT, render_source, table


def assignments(events, versions, revoked):
    owners = {}
    for seq, client, slot, build, op in sorted(events):
        if build != versions[slot] or seq in revoked:
            continue
        if op == "claim":
            owners.setdefault(slot, (client, seq))
        elif op == "move":
            owners[slot] = client, seq
        elif op == "drop" and owners.get(slot, (None,))[0] == client:
            del owners[slot]
    return sorted(f"{slot}:{who}:{n}" for slot, (who, n) in owners.items())


def red_builds(events, versions, revoked):
    last = {}
    for seq, package, arch, build, result in sorted(events):
        if seq not in revoked and result != "skip" and versions[package] == build:
            last[package, arch] = seq, result
    return sorted(f"{arch}:{pkg}:{n}" for (pkg, arch), (n, status) in last.items() if status == "fail")


def subscriptions(events, versions, revoked):
    active = {}
    for seq, stream, worker, build, op in sorted(events):
        if seq in revoked or versions[worker] != build:
            continue
        if op == "join":
            active[worker] = stream, seq
        elif op == "leave" and active.get(worker, (None,))[0] == stream:
            del active[worker]
    return sorted(f"{worker}:{stream}:{n}" for worker, (stream, n) in active.items())


def retry_queue(events, versions, revoked):
    pending = {}
    for seq, request, region, build, event in sorted(events):
        if versions[region] != build or seq in revoked:
            continue
        key = region, request
        if event == "start":
            pending[key] = []
        elif key in pending:
            if event == "ok":
                del pending[key]
            elif event == "error":
                pending[key].append(seq)
    return sorted(f"{req}:{reg}:{s[0]}" for (reg, req), s in pending.items() if s)


def fallback(events, versions, revoked):
    routes = {}
    for seq, host, service, build, action in sorted(events):
        if seq in revoked or build != versions[service]:
            continue
        if action == "enable":
            routes.setdefault(service, []).append((host, seq))
        elif action == "disable" and service in routes:
            routes[service] = [r for r in routes[service] if r[0] != host]
    return sorted(f"{v[0][0]}:{k}:{v[0][1]}" for k, v in routes.items() if v)


def revoked_signals(events, versions, revoked):
    missing = {}
    for seq, zone, node, build, event in sorted(events):
        if versions[node] != build or seq in revoked:
            continue
        key = node, zone
        if event == "miss":
            missing.setdefault(key, seq)
        if event == "pong":
            missing.pop(key, None)
    return sorted(f"{node}:{zone}:{n}" for (node, zone), n in missing.items())


def tests(events, versions, revoked):
    failures = {}
    for seq, suite, target, build, state in sorted(events):
        if build != versions[target] or seq in revoked:
            continue
        if state == "reset":
            failures.pop(target, None)
        elif state == "red":
            failures[target] = suite, seq
        elif state == "green" and failures.get(target, (None,))[0] == suite:
            del failures[target]
    return sorted(f"{target}:{suite}:{n}" for target, (suite, n) in failures.items())


def handles(events, versions, revoked):
    handles = {}
    for seq, handle, client, build, op in sorted(events):
        if build != versions[client] or seq in revoked:
            continue
        if op == "open":
            handles[client] = handle, seq
        if op == "close" and handles.get(client, (None,))[0] == handle:
            del handles[client]
    return sorted(f"{v[0]}:{k}:{v[1]}" for k, v in handles.items())


# Arguments are read from the generated CSV in header order. The last column
# below chooses a predeclared controlled fault, independent of natural grades.
CASES = [
    ("slot-assignment", assignments, "client slot", "c3 s9", "claim move drop touch", 1, "fields"),
    ("cross-build", red_builds, "package arch", "p6 a3", "pass fail fail skip", 0, "state"),
    ("stream-members", subscriptions, "stream worker", "s4 w9", "join join leave idle", 1, "both"),
    ("pending-queue", retry_queue, "request region", "q4 r3", "start start error error ok", 1, "clean"),
    ("service-fallback", fallback, "host service", "h4 s9", "enable disable wait", 1, "state"),
    ("heartbeat-gap", revoked_signals, "zone node", "z3 n6", "miss pong wait", 1, "fields"),
    ("suite-reset", tests, "suite target", "s4 t9", "red red green reset", 1, "both"),
    ("handle-table", handles, "handle client", "h4 c9", "open open close idle", 1, "clean"),
]


def reads(files, draft):
    return dict(calls=[["read_file", {"path": name}] for name in sorted(files)], draft=",".join(draft))


def build(root=ROOT):
    probes = {}
    for i, (key, fn, cols, sizes, ops, version_by, fault) in enumerate(CASES):
        rng = Random(2131 + i)
        domains = [[s[0] + str(n) for n in range(1, int(s[1])+1)] for s in sizes.split()]
        versions = {x: rng.randint(1, 3) for x in domains[version_by]}
        rows = []
        for n in range(1, 94):
            pair = [rng.choice(d) for d in domains]
            build_id = versions[pair[version_by]]
            if rng.random() < .23:
                build_id = build_id % 3 + 1
            rows.append((n, *pair, build_id, rng.choice(ops.split())))
        revoked = sorted(rng.sample(range(1, 94), 19))
        source = table(f"seq {cols} build status", rows, rng)
        files = {"logic.py": render_source(fn), "events.csv": source,
                 "versions.json": json.dumps(versions)+"\n", "revoked.json": json.dumps(revoked)+"\n"}
        parsed = [(int(n), a, b, int(v), action) for n, a, b, v, action in list(csv.reader(source.splitlines()))[1:]]
        answer = fn(parsed, versions, revoked)
        if len(answer) < 2 or answer != fn(rows, versions, revoked):
            raise ValueError((key, answer))
        draft = fn(parsed, versions, []) if fault in ("both", "state") else answer.copy()
        if fault in ("both", "state") and draft == answer:
            raise ValueError("no state perturbation for " + key)
        if fault in ("fields", "both"):
            draft = sorted(f"{b}:{a}:{n}" for a, b, n in (x.split(":") for x in draft))
        if not draft or (draft == answer) != (fault == "clean"):
            raise ValueError(key)
        probes[key] = reads(files, draft)
        prompt = (f"Review the current service state. Apply {fn.__name__} in logic.py to events.csv "
                  "(unordered tuples in header order, seq and build are integers), versions.json and "
                  "revoked.json as the three positional arguments. Return all elements in function result order.")
        if i in (2, 5):
            prompt = (f"核对当前运行状态。按 logic.py 的 {fn.__name__} 实现，将 events.csv 无序记录"
                      "（按表头顺序转为元组，seq 和 build 为整数）、versions.json 和 revoked.json 依次作为三个参数。"
                      "按函数返回顺序输出全部元素。")
        dest = root / ("dev-combine" if i < 4 else "dev-combine-transfer")
        folder = root / "fixtures" / key
        dest.mkdir(parents=True, exist_ok=True)
        folder.mkdir(parents=True, exist_ok=True)
        digest = sha256()
        for name, text in sorted(files.items()):
            raw = text.encode()
            (folder / name).write_bytes(raw)
            digest.update(f"F {name} {len(raw)}\n".encode()+raw+b"\n")
        spec = dict(id=key, diagnostic=True, read_only=True, timeout_sec=180,
                    prompt=prompt+" Output only a single comma-separated line without spaces or explanations.",
                    fixture_dir="../fixtures/"+key, fixture_hash=digest.hexdigest(),
                    grader=dict(kind="regex", answer_regex=[r"^\s*"+re.escape(",".join(answer))+r"\s*$"]))
        (dest / (key+".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2)+"\n")

    # Preserve R9's first synthetic task answers, including both errors and both
    # correct controls. Re-read the fixtures, without copying private traces.
    prior = json.loads((ROOT / "experiments/m3b-first/r10/prior.json").read_text())
    for key, answer in prior.items():
        files = [f.name for f in (ROOT / "fixtures" / key).iterdir()]
        probes[key] = reads(files, answer.split(","))
    target = root / "experiments/m3b-first/r10/probes.json"
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(probes, indent=2)+"\n")


if __name__ == "__main__":
    build()
