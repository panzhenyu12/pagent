"""Synthetic error histories. No private logs or runtime data are inputs."""
from build_focused_v2 import ROOT, table
from collections import Counter, defaultdict
from hashlib import sha256
import json
from random import Random


def build():
    tasks = ROOT / "trace-cases"
    tasks.mkdir(exist_ok=True)
    for seed, name in enumerate(["connection-bursts", "auth-recovery", "tool-validation"], 81):
        rng = Random(seed)
        records, groups = [], defaultdict(list)
        for s in "abcdef":
            for turn in range(1, 7):
                for call in range(1, rng.choice([2, 3, 4, 5])):
                    status = rng.choice(["ok", "401", "connect", "bad_shape", "timeout", "connect", "ok"])
                    # Headers are simulated statuses, never credentials or payloads.
                    records.append((s, turn, call, status))
                    groups[s, turn].append(status)
        if name == "connection-bursts":
            prompt = ("只考虑至少一次 connect 的请求。按会话统计 connect 报错总次数、涉及的不同请求数、其中最终状态仍为 connect 的请求数。"
                      "按会话升序输出 session:次数:请求数:仍失败数。")
            values = defaultdict(Counter)
            for (s, _), v in groups.items():
                if "connect" in v:
                    values[s].update(errors=v.count("connect"), requests=1, failed=int(v[-1]=="connect"))
            items = [f"{s}:{c['errors']}:{c['requests']}:{c['failed']}" for s,c in sorted(values.items())]
        elif name == "auth-recovery":
            prompt = ("仅统计出现过 401 的请求。最后一次 401 后有 ok 计 recovered，"
                      "否则若最后状态仍为 401 计 auth，其余计 other。只列有 401 的会话，按会话升序输出 session:recovered数:auth数:other数。")
            values = defaultdict(Counter)
            for (s, _), v in groups.items():
                if "401" in v:
                    suffix = v[len(v) - v[::-1].index("401"):]
                    values[s]["recovered" if "ok" in suffix else ("other" if suffix else "auth")] += 1
            items = [f"{s}:{c['recovered']}:{c['auth']}:{c['other']}" for s,c in sorted(values.items())]
        else:
            prompt = ("bad_shape 表示工具参数校验失败。找出出现过 bad_shape 且最后一次 bad_shape 后没有 ok 的请求。"
                      "按会话升序、turn 数值升序列出 session/turn@最后一次bad_shape的call。")
            items = []
            for (s,t), v in sorted(groups.items()):
                if "bad_shape" in v:
                    last = len(v)-v[::-1].index("bad_shape")
                    if "ok" not in v[last:]:
                        items.append(f"{s}/{t}@{last}")
        fixture = ROOT / "fixtures" / name
        fixture.mkdir(exist_ok=True)
        data = table("session turn call status", records, rng).encode()
        (fixture / "events.csv").write_bytes(data)
        digest = sha256(f"F events.csv {len(data)}\n".encode()+data+b"\n").hexdigest()
        spec = {"id":name, "tags":["trace-triage"], "read_only":True, "timeout_sec":150,
                "prompt":"读取 events.csv。每个 session+turn 是一个独立请求，按 call 数值升序处理全部记录，中途 ok 也继续。"+prompt+
                         "只输出一行，英文逗号分隔，不加空格或说明。",
                "fixture_dir":"../fixtures/"+name, "fixture_hash":digest,
                "grader":{"kind":"regex", "answer_regex":[r"^\s*"+",".join(items)+r"\s*$"]}}
        (tasks/(name+".json")).write_text(json.dumps(spec,ensure_ascii=False,indent=2)+"\n")


if __name__ == "__main__":
    build()
