"""Rebuild the six synthetic cases in focused-v2. No access to private traces."""
from collections import defaultdict
import csv
import hashlib
import io
import json
from pathlib import Path
from random import Random

ROOT = Path(__file__).resolve().parent


def table(header, rows, rng):
    rows = list(rows)
    rng.shuffle(rows)
    out = io.StringIO()
    writer = csv.writer(out, lineterminator="\n")
    writer.writerow(header.split())
    writer.writerows(rows)
    return out.getvalue()


def cases():
    # Each family has two variants. All identifiers, timings and records are synthetic.
    for variant in range(2):
        rng = Random(311 + variant)
        attempts, reports, result = [], [], defaultdict(list)
        for tenant in "pqr":
            for number in range(1, 15):
                key = (tenant, f"r{number:02}")
                for attempt in range(1, rng.randint(2, 4)):
                    status = rng.choice([200, 429, 499, 500, 502, 503])
                    env = rng.choice(["lab", "live", "live", "live"])
                    attempts.append((*key, attempt, status, env))
                    for seq in range(1, rng.randint(2, 4)):
                        cause = rng.choice(["quota", "route", "peer"])
                        duration = rng.randrange(4, 100)
                        reports.append((*key, attempt, seq, cause, duration))
                if env == "live" and (500 <= status <= 599 if variant == 0 else status in (429, 503)):
                    result[tenant if variant == 0 else cause].append(duration)
        condition = "500 到 599（含两端）" if variant == 0 else "429 或 503"
        group = "tenant" if variant == 0 else "最终报告的 cause"
        prompt = (f"读取 attempts.csv 和 reports.csv。每个 tenant+rid 跨环境选最大 attempt，之后只保留 env=live 且 status 为{condition}的请求。"
                  "按 tenant+rid+attempt 关联报告，只取 seq 最大的一条。"
                  f"按{group}分组，组名升序输出 组名:请求数:ms总和，只列非空组。")
        files = {"attempts.csv": table("tenant rid attempt status env", attempts, rng),
                 "reports.csv": table("tenant rid attempt seq cause ms", reports, rng)}
        yield ["retry-boundary", "retry-origin"][variant], "retry-attribution", prompt, files, [
            f"{key}:{len(values)}:{sum(values)}" for key, values in sorted(result.items())]

    for variant in range(2):
        rng = Random(421 + variant)
        workers, jobs, edits, result = [], [], [], defaultdict(list)
        for pool in "abcd":
            delete, pre, grace, timeout = (rng.randrange(20, 40), rng.randrange(2, 10),
                                            rng.randrange(9, 24), rng.randrange(4, 19))
            workers.append((pool, delete, pre, grace, timeout))
            term = delete + pre
            stop = min(delete + grace, term + timeout)
            for i in range(1, 21):
                key = (pool, f"j{i:02}")
                start = rng.randrange(term-20, term+3)
                end = start + rng.randrange(5, 40)
                ttl = rng.randrange(8, 38)
                jobs.append((*key, start, end, ttl))
                for rev in range(1, rng.randrange(1, 4)):
                    end = start + rng.randrange(5, 40)
                    edits.append((*key, rev, end))
                cutoff = min(start + ttl, stop)
                if start < term and end > cutoff and ((start + ttl < stop) == bool(variant)):
                    result[pool].append(end-cutoff)
        winner = "TTL 严格早于强停" if variant else "强停早于或等于 TTL 到期"
        prompt = ("读取 pools.csv、jobs.csv、edits.csv，时间均为绝对秒或秒数。每个 pool+id 的 end 由最大 rev 覆盖，无修订用原值。"
                  "TERM=delete+pre，强停=min(delete+grace,TERM+timeout)，TTL 到期=start+ttl，实际中断=min(强停,TTL 到期)。"
                  f"只统计 start 严格早于 TERM、最终 end 严格晚于实际中断且{winner}的任务（即使中断早于 TERM 也按此规则）。"
                  "按 pool 升序输出 pool:任务数:损失总秒数，损失=end-实际中断，只列非空组。")
        files = {"pools.csv": table("pool delete pre grace timeout", workers, rng),
                 "jobs.csv": table("pool id start end ttl", jobs, rng),
                 "edits.csv": table("pool id rev end", edits, rng)}
        yield ["shutdown-cutoff", "expiry-cutoff"][variant], "shutdown", prompt, files, [
            f"{key}:{len(values)}:{sum(values)}" for key, values in sorted(result.items())]

    for variant in range(2):
        rng = Random(557 + variant)
        patches = [f"s{i:02}" for i in range(1, 28)]
        events, active = [], {}
        for seq in range(1, 151):
            branch = rng.choice("XY")
            patch = rng.choice(patches)
            author = rng.choice(["human", "auto"])
            action = rng.choice(["apply", "undo", "release", "apply+release", "undo", "apply"])
            events.append((seq, branch, patch, author, action))
            key = (branch, patch)
            if action == "release" and author == "auto":
                continue
            if action == "undo":
                active.pop(key, None)
            elif variant or key not in active:
                active[key] = seq
        upstream = {(b, p) for b in "XY" for p in rng.sample(patches, 7)}
        choice = "更新为最近一次有效激活序号" if variant else "保持本次激活周期的首次序号"
        prompt = ("读取 history.csv 与 merged.csv。按 seq 数值升序从空状态处理每个 branch+patch，忽略 author=auto 且 action 恰好等于 release 的记录。"
                  f"undo 移除，其余均激活。重复激活{choice}，移除后再激活从新序号开始。"
                  "最后剔除 merged.csv 已有的 branch+patch，按有效激活序号升序输出 branch/patch@序号。")
        files = {"history.csv": table("seq branch patch author action", events, rng),
                 "merged.csv": table("branch patch", sorted(upstream), rng)}
        yield ["replay-first", "replay-last"][variant], "rebase", prompt, files, [
            f"{b}/{p}@{seq}" for (b, p), seq in sorted(active.items(), key=lambda x: x[1])
            if (b, p) not in upstream]


def build(dest):
    tasks = dest / "focused-v2"
    tasks.mkdir(parents=True, exist_ok=True)
    for task, tag, prompt, files, fields in cases():
        fixture = dest / "fixtures" / task
        fixture.mkdir(parents=True, exist_ok=True)
        digest = hashlib.sha256()
        for name, text in sorted(files.items()):
            data = text.encode()
            (fixture / name).write_bytes(data)
            digest.update(f"F {name} {len(data)}\n".encode() + data + b"\n")
        spec = {"id": task, "tags": [tag],
                "prompt": prompt + "各项用英文逗号分隔，仅输出一行，不加空格、引用、代码块或解释。",
                "timeout_sec": 150, "read_only": True,
                "fixture_dir": "../fixtures/" + task, "fixture_hash": digest.hexdigest(),
                "grader": {"kind": "regex", "answer_regex": [r"^\s*" + ",".join(fields) + r"\s*$"]}}
        (tasks / (task + ".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2) + "\n")
        print(task, sum(s.count("\n") for s in files.values()), "lines,", len(fields), "items")


if __name__ == "__main__":
    build(ROOT)
