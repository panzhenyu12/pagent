"""Verify the fixed-exposure crossover from a public snapshot or local raw traces."""
import argparse
from collections import Counter
from datetime import datetime
from hashlib import sha256
import json
import math
from pathlib import Path

from compare_rg import load_run
from review_audit import digest, verify_specs, verify_trial
from compare_review import ROOT, WEIGHTS, cost, tokens
from replay_m3b_followup import RUNS, SIDES, SNAPSHOT, compare, read

SAVED = SNAPSHOT.with_name("r07.json")
RUN = RUNS / "stability/r07"
PRIMARY = "skill-fresh"
REPEATS = ("skill-transfer", "skill-stress")


def verify_plan(plan):
    previous = read(SAVED.with_name("r06.json"))
    base = SAVED.with_name("incumbent.md").read_text().rstrip("\r\n")
    name = previous["skill"]
    if (plan["base_prompt"] != digest(base) or len(plan["arms"]) != 2
            or plan["k_per_order"] < 1 or set(plan["splits"]) != {PRIMARY, *REPEATS}
            or plan["arms"][0]["Fingerprint"] == plan["arms"][1]["Fingerprint"]):
        raise ValueError("changed experiment plan")
    meta = None
    for a, path, expected in zip(plan["arms"], (ROOT / "skill-seeds", SAVED.with_name("r06")),
                                 (previous["seed"]["digest"], previous["digest"])):
        raw = (path / name / "SKILL.md").read_bytes()
        head, body = raw.decode().split("\n---\n", 1)
        system = base + "\n\n# Skill: " + name + "\n\n" + head + "\n---\n" + body.strip()
        if (not body.strip() or meta is not None and head != meta or a["Name"] != name
                or a["FileSHA256"] != expected or sha256(raw).hexdigest() != expected
                or digest(system) != a["SystemSHA256"]):
            raise ValueError("skill or rendered system prompt drift")
        meta = head

    return verify_specs(plan)


def collect(folder, plan, tools, blocks):
    specs = verify_plan(plan)
    rows = {key: [] for key in specs}
    last_end = None
    for block in range(blocks):
        pair = {key: [None, None] for key in specs}
        for side in (block % 2, 1 - block % 2):
            directory = folder / f"b{block+1:02}-{SIDES[side]}"
            trials = load_run(directory)
            if trials.keys() != {(key, 0) for key in specs}:
                raise ValueError("unbalanced batch")
            ends = []
            for (key, _), t in trials.items():
                events = list(map(json.loads, (directory / "traces" / (key + "_t0.jsonl")).read_text().splitlines()))
                if last_end and datetime.fromisoformat(events[0]["ts"]) < last_end:
                    raise ValueError("wrong crossover order")
                ends.append(datetime.fromisoformat(events[-1]["ts"]))
                pair[key][side] = verify_trial(t, events, specs[key], plan, plan["arms"][side], tools)
            last_end = max(ends)
        for key in specs:
            rows[key].append(pair[key])
    return rows


def totals(rows, keys, which):
    pairs = [(a, b) for key in keys for i, (a, b) in enumerate(rows[key]) if i in which]
    return [dict(n=len(side), passed=sum(r[0] for r in side), steps=sum(r[1] for r in side),
                 truncated=sum(r[6] for r in side), guard=sum(r[7] for r in side), reasoning=sum(r[8] for r in side),
                 usage={k: sum(r[i] for r in side) for i, k in enumerate(WEIGHTS, 2)})
            for side in zip(*pairs)]


def stability(rows, splits, n):
    def gain(keys, which):
        return sum(rows[key][i][1][0] - rows[key][i][0][0] for key in keys for i in which)

    fresh = splits[PRIMARY]
    orders = [gain(fresh, range(start, n, 2)) for start in (0, 1)]
    leave_out = {k: gain(set(fresh) - {k}, range(n)) for k in fresh}
    repeat = [gain(splits[s], range(n)) for s in REPEATS]
    return dict(orders=orders, leave_out=leave_out, repeat=repeat,
                stable=min(orders) > 0 and min(leave_out.values()) > 0 and min(repeat) >= 0)


def verify(folder):
    m = read(folder / "manifest.json")
    result = read(folder / "result.json")
    d, total = result["Decision"], result["Total"]
    cmp = d["comparison"]
    n = 2 * m["k_per_order"]
    rows = collect(folder, m, result["ToolsSHA256"], n)
    a, b = totals(rows, rows, range(n))
    if (not d["diagnostic"] or d["accepted"] or cmp["invalid"] or cmp["dropped_pairs"]
            or cmp["valid_pairs"] != a["n"] or d["tokens_before"] != tokens(a["usage"])
            or d["tokens_after"] != tokens(b["usage"])
            or any(total["usage"][k] != a["usage"][k] + b["usage"][k] for k in WEIGHTS)):
        raise ValueError("invalid diagnostic comparison or billing")
    for key, summary in zip(("incumbent", "candidate"), (a, b)):
        if (not math.isclose(cmp[key + "_score"], summary["passed"] / summary["n"])
                or not math.isclose(cmp[key + "_cost"], cost(summary["usage"]) / summary["n"])):
            raise ValueError("result drift")
    return dict(plan=m, tools=result["ToolsSHA256"], rows=rows, total=total,
                scores=[a["passed"], b["passed"]], stability=stability(rows, m["splits"], n))


def report(data):
    plan, rows = data["plan"], data["rows"]
    splits = plan["splits"]
    n = 2 * plan["k_per_order"]
    if (verify_plan(plan).keys() != rows.keys() or len(data["tools"]) != 64
            or any(len(v) != n for v in rows.values())
            or any(len(pair) != 2 for v in rows.values() for pair in v)
            or any(len(r) != 9 or any(type(i) is not int or i < 0 for i in r)
                   or max(r[0], r[6], r[7]) > 1 or not r[1] or sum(r[2:6]) == 0 or r[8] > r[5]
                   for v in rows.values() for pair in v for r in pair)):
        raise ValueError("incomplete snapshot")
    both = totals(rows, rows, range(n))
    usage = Counter(both[0]["usage"]) + Counter(both[1]["usage"])
    total = data["total"]
    finding = stability(rows, splits, n)
    if (data["scores"] != [s["passed"] for s in both] or data["stability"] != finding
            or sum(s["reasoning"] for s in both) != total["usage"].get("reasoning", 0)
            or any(total["usage"][k] != usage[k] for k in WEIGHTS)
            or tokens(usage) != total["tokens"] or not math.isclose(cost(usage), total["units"])):
        raise ValueError("inconsistent score, stability or costs")

    for split in (PRIMARY, *REPEATS):
        compare(split, *totals(rows, splits[split], range(n)))
        for key in splits[split]:
            compare(key, *totals(rows, [key], range(n)))
    for i in range(n):
        compare(f"new {i+1} " + ("BA" if i % 2 else "AB"), *totals(rows, splits[PRIMARY], [i]))
    for i, order in enumerate(("AB", "BA")):
        compare("new " + order, *totals(rows, splits[PRIMARY], range(i, n, 2)))
        compare("all " + order, *totals(rows, rows, range(i, n, 2)))
    compare("all", *both)
    print("new-task gains by order, omitted task, repeat gains and verdict", finding)
    print("verified steps", *(side["steps"] for side in both))
    print("truncated", *(s["truncated"] for s in both), "guard", *(s["guard"] for s in both))
    print("total tokens", total["tokens"], "weighted", round(total["units"], 1))
    return finding


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    parser.add_argument("--run", type=Path, default=RUN)
    args = parser.parse_args()
    saved = read(SAVED)
    if args.verify_runs and verify(args.run) != saved:
        raise ValueError("snapshot differs from traces")
    report(saved)
