"""Frozen development diagnostics. All programs and logs are synthetic.
The fixture code comes from these pure functions, never from sessions or model output.
"""
from hashlib import sha256
from inspect import getsource
import json
from random import Random
import re

from build_focused_v2 import ROOT, table
from dev_patches import cases as patches


def bridge(events):
    pending = {}
    for seq, channel, request, op in sorted(events):
        key = channel, request
        if op in ("decode", "deadline", "oversize"):
            pending.setdefault(key, (seq, op))
        elif op == "delivered":
            pending.pop(key, None)
        # Reconnect, wrap and queue do not complete a request.
    return pending


def compile_job(events):
    jobs = {}
    for seq, package, attempt, status in sorted(events):
        key = package, attempt
        if status == "begin":
            jobs[key] = []
        elif key in jobs:
            if status == "exit0":
                del jobs[key]
            elif status in ("syntax", "missing", "types"):
                jobs[key].append((seq, status))
    return {key: failures[0] for key, failures in jobs.items() if failures}


def select_backend(global_conf, repo, env, args):
    conf = {**global_conf, **repo}
    if env.get("route"):
        conf["route"] = env["route"]
    conf.update({k: v for k, v in args.items() if v is not None})
    if conf.get("offline") or env.get("ci") and not conf.get("live"):
        return "local"
    if conf.get("route") == "auto":
        return "relay" if conf["region"] == "west" else "origin"
    return conf.get("route") or "disabled"


def retry_loop(steps, retries, safe, backup):
    lane, left = "primary", retries
    for i, code in enumerate(steps, 1):
        if code == 200:
            return f"{lane}-{i}-ok"
        if code == 404 or (not safe and code != 429):
            return f"{lane}-{i}-stop"
        if code == 503 and backup and lane == "primary":
            lane = "backup"
        elif left:
            left -= 1
        else:
            return f"{lane}-{i}-fail"
    return "pending"


def merge_gate(events, heads):
    latest = {}
    for seq, pr, sha, suite, result in sorted(events):
        if heads[pr] == sha and result != "skip":
            latest[pr, suite] = result
    return {p: [s for s in ("api", "ui") if latest.get((p, s)) != "pass"] for p in heads}


def canary_gate(events, manifest):
    verified = set()
    for seq, service, build, event in sorted(events):
        if manifest[service] != build:
            continue
        if event in ("deploy", "rollback", "smoke-fail"):
            verified.discard(service)
        if event == "smoke-pass":
            verified.add(service)
    return verified


def dispatch(route, env, flag, reason):
    mode = flag if flag is not None else env.get("mode", route["mode"])
    if mode == "off":
        return "skip"
    if mode == "strict" and reason != "temporary":
        return "reject"
    if reason in route["retry"]:
        return "retry"
    return "queue" if env.get("async") else "abort"


def rollback(events):
    failed, active = {}, {}
    for seq, service, version, op in sorted(events):
        key = service, version
        if op == "start":
            active[service] = version
        elif active.get(service) == version:
            if op == "verified":
                failed.pop(key, None)
            elif op in ("schema", "migration", "crash"):
                failed.setdefault(key, (seq, op))
    return {key: value for key, value in failed.items() if active[key[0]] == key[1]}


def render_source(fn):
    return getsource(fn).strip() + "\n"


def fault_answer(rows):
    return [f"{k[0]}:{k[1]}:{seq}:{reason}" for k, (seq, reason) in sorted(rows.items(), key=lambda x: x[1][0])]


def cases():
    rng = Random(81201)
    events = [(i, rng.choice("ABC"), rng.randint(1, 6),
               rng.choice(["decode", "deadline", "oversize", "delivered", "delivered", "queue", "wrap", "reconnect"]))
              for i in range(1, 98)]
    yield ("bridge-origin", "用 bridge.py 还原浏览器桥接层的故障。events.csv 乱序，seq 是整数。请列出最终仍在 pending 中的请求，"
           "按记录的根因 seq 升序输出 channel:request:seq:op。只计同一请求，不能把连接恢复当成交付成功。",
           {"bridge.py": render_source(bridge), "events.csv": table("seq channel request op", events, rng)},
           fault_answer(bridge(events)))

    rows = []
    for i in range(1, 105):
        rows.append((i, rng.choice("ABCD"), rng.randint(1, 4), rng.choice(
            ["begin", "begin", "syntax", "types", "types", "missing", "exit0", "warn", "exit1"])))
    yield ("compiler-origin", "Use the implementation in collector.py on the interleaved build.csv. The rows are "
           "shuffled and seq is numeric. Report every entry returned by compile_job, ordered by the seq of its "
           "stored cause as package:attempt:seq:status. A new begin resets only that key.",
           {"collector.py": render_source(compile_job), "build.csv": table("seq package attempt status", rows, rng)},
           fault_answer(compile_job(rows)))

    base = {"route": "auto", "region": "east", "live": False, "offline": False}
    repos = [{"live": True, "route": "relay"}, {"offline": True}, {"region": "west"}, {"route": "origin"}]
    envs = [{"ci": True}, {"route": "auto", "ci": True}, {"route": ""}, {"route": "relay"}]
    args = [{"route": ""}, {"live": True, "offline": False}, {"route": None}, {"route": "auto"}, {"route": "origin"}]
    requests = [(i, rng.randrange(4), rng.randrange(4), rng.randrange(5)) for i in range(1, 22)]
    profiles = {"global_conf": base, "repo": repos, "env": envs, "args": args}
    yield ("config-dispatch", "追查路由配置。对 calls.csv 的每次调用读取 profiles.json，三列索引均从 0 开始。"
           "按 route.py 的 select_backend 实际执行结果，按 id 数值升序只列结果不是 local 的调用，格式 id:返回值。",
           {"route.py": render_source(select_backend), "profiles.json": json.dumps(profiles, indent=2) + "\n",
            "calls.csv": table("id repo env args", requests, rng)},
           [f"{i}:{v}" for i, r, e, a in requests
            if (v := select_backend(base, repos[r], envs[e], args[a])) != "local"])

    calls = []
    for i in range(1, 22):
        steps = [rng.choice([429, 429, 503, 503, 500, 200, 404]) for _ in range(5)]
        calls.append((i, rng.randint(0, 3), rng.choice([True, True, False]), rng.choice([True, False]), *steps))
    yield ("retry-branch", "Read client.py and cases.csv. Each row calls retry_loop with all five integer codes "
           "as steps. The safe and backup columns are booleans. Return id:result for each call that does not "
           "return a string ending in -ok. Sort by numeric id. Use the actual implementation.",
           {"client.py": render_source(retry_loop),
            "cases.csv": table("id retries safe backup s1 s2 s3 s4 s5", calls, rng)},
           [f"{i}:{v}" for i, r, s, b, *codes in calls if not (v := retry_loop(codes, r, s, b)).endswith("-ok")])

    heads = {f"p{i:02}": rng.randint(2, 5) for i in range(1, 13)}
    jobs = []
    for i in range(1, 109):
        pr = rng.choice(list(heads))
        jobs.append((i, pr, heads[pr] - rng.choice([0, 0, 0, 1]), rng.choice(["api", "ui"]),
                     rng.choice(["pass", "pass", "fail", "skip"])))
    yield ("merge-proof", "请根据 ci.py 判定变更能否合入。heads.json 提供当前版本，ci.csv 是乱序流水线记录，"
           "sha 和 seq 为整数。按 pr 升序列出仍被阻塞的变更，输出 pr:未通过套件；两个套件都缺少通过证据时写 api+ui。",
           {"ci.py": render_source(merge_gate), "heads.json": json.dumps(heads) + "\n",
            "ci.csv": table("seq pr sha suite result", jobs, rng)},
           [f"{p}:{'+'.join(missing)}" for p, missing in merge_gate(jobs, heads).items() if missing])

    manifest = {f"s{i:02}": rng.randint(3, 6) for i in range(1, 17)}
    runs = []
    for i in range(1, 107):
        service = rng.choice(list(manifest))
        runs.append((i, service, manifest[service] - rng.choice([0, 0, 1]), rng.choice(
            ["deploy", "rollback", "smoke-fail", "smoke-pass", "smoke-pass", "ready"])))
    yield ("canary-proof", "Which services are currently verified by canary_gate in verify.py? Use manifest.json and "
           "events.csv, treating seq and build as integers. The log is out of order. Return only the service names "
           "sorted alphabetically. A ready message alone does not verify the release.",
           {"verify.py": render_source(canary_gate), "manifest.json": json.dumps(manifest) + "\n",
            "events.csv": table("seq service build event", runs, rng)},
           sorted(canary_gate(runs, manifest)))

    patch_cases = list(patches())
    yield from patch_cases[:2]

    routes = [{"mode": "strict", "retry": ["temporary"]}, {"mode": "off", "retry": ["quota", "temporary"]},
              {"mode": "normal", "retry": ["quota"]}]
    environments = [{}, {"mode": "strict", "async": True}, {"async": True}, {"mode": "normal"}]
    flags = [None, "off", "normal", "strict"]
    probes = [(i, rng.randrange(3), rng.randrange(4), rng.randrange(4), rng.choice(["temporary", "quota", "bad"]))
              for i in range(1, 23)]
    yield ("queue-flags", "审查队列分流逻辑。按 worker.py 运行 samples.csv 的每一行。route、env、flag 分别是 config.json 中对应"
           "数组的零起始索引。列出所有既不 skip 也不 reject 的请求，按 id 数值升序输出 id:返回值。",
           {"worker.py": render_source(dispatch), "config.json": json.dumps(dict(route=routes, env=environments, flag=flags))+"\n",
            "samples.csv": table("id route env flag reason", probes, rng)},
           [f"{i}:{ans}" for i, r, e, f, cause in probes
            if (ans := dispatch(routes[r], environments[e], flags[f], cause)) not in ("skip", "reject")])

    deployments = []
    for i in range(1, 115):
        service = rng.choice("ABCDEFGH")
        deployments.append((i, service, rng.randint(1, 2), rng.choice(
            ["start", "start", "start", "migration", "schema", "crash", "verified", "verified", "heartbeat"])))
    yield ("rollback-origin", "Apply rollback in monitor.py to the unordered deploy.csv. seq and version are numeric. "
           "Report the unresolved causes for the currently active versions exactly as returned. Sort by the seq of "
           "the stored cause and give service:version:seq:op. Starting a version does not clear previous failures.",
           {"monitor.py": render_source(rollback), "deploy.csv": table("seq service version op", deployments, rng)},
           fault_answer(rollback(deployments)))


    yield from patch_cases[2:]


def build(root):
    for i, (name, prompt, files, answer) in enumerate(cases()):
        split = "dev-review" if i < 8 else "dev-transfer"
        dest, folder = root / split, root / "fixtures" / name
        dest.mkdir(parents=True, exist_ok=True)
        folder.mkdir(parents=True, exist_ok=True)
        digest = sha256()
        for filename, text in sorted(files.items()):
            raw = text.encode()
            (folder / filename).write_bytes(raw)
            digest.update(f"F {filename} {len(raw)}\n".encode() + raw + b"\n")
        if not answer:
            raise ValueError(name)
        label = ",".join(answer)
        spec = dict(id=name, diagnostic=True, read_only=True, timeout_sec=180,
                    prompt=prompt + " Output only one comma-separated line without spaces, code fences or explanations.",
                    fixture_dir="../fixtures/" + name, fixture_hash=digest.hexdigest(),
                    grader=dict(kind="regex", answer_regex=[r"^\s*" + re.escape(label) + r"\s*$"]))
        (dest / (name + ".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    build(ROOT)
