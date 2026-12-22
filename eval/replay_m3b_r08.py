"""Recompute shared-draft outcomes. --verify-runs additionally audits private traces."""
import argparse
from collections import Counter
import math
import re
from hashlib import sha256

from compare_review import ROOT, cost, grade, tokens
from replay_m3b_followup import RUNS, SNAPSHOT, read
from review_audit import (batch, check_review, compare, digest, prefix, totals, trace,
                          usage, verify_specs, verify_trial)

RUN = RUNS / "stability/r08"
SAVED = SNAPSHOT.with_name("r08.json")
RULES = read(SAVED.with_suffix("") / "rules.json")
ARMS = ["draft", *(r["name"] for r in RULES)]


def coverage(events):
    """Post hoc trace diagnostic only. No grade, key, or file content is used.

    Check whether a single read_file result covers each indicated tail.
    Other ways of obtaining the evidence are outside this narrow measure.
    """
    hints, reads = set(), []
    for event in events:
        for item in event.get("message", {}).get("tool_results", []):
            text = item.get("content", "")
            if item.get("is_error"):
                continue
            if item["tool_name"] == "rg_search" and text.startswith("[rg_search truncated:"):
                hints.update(re.findall(r'^read_file\(path="([^"]+)", start_line=(\d+)', text, re.M))
            if item["tool_name"] == "read_file":
                reads.extend(re.findall(r"^\[file (.+?) \| lines (\d+)-(\d+) of (\d+)\]", text))
    gaps = sum(not any(p == f and int(start) <= int(n) <= int(end) and end == total
                       for f, start, end, total in reads) for p, n in hints)
    return [len(hints), gaps]


def collect(folder, omission=False):
    plan, result = read(folder / "manifest.json"), read(folder / "result.json")
    if digest((ROOT.parent / "harness/system_prompt.md").read_text().rstrip("\r\n")) != plan["system"]:
        raise ValueError("system prompt drift")
    if omission:
        src = (RUN / "b01-p00/trials.jsonl").read_bytes()
        if sha256(src).hexdigest() != plan["omission_source"] or (folder / "b01-p00").exists():
            raise ValueError("wrong omission source")
    specs = verify_specs(plan)
    arm = dict(Fingerprint=plan["fingerprint"], SystemSHA256=plan["system"])
    rows = {key: [] for key in specs}
    evidence = {key: [] for key in specs}
    repairs = 0
    for block in range(plan["k"]):
        drafts = {}
        for pos in range(len(ARMS)):
            directory = (RUN if omission and pos == 0 else folder) / f"b{block+1:02}-p{pos:02}"
            trials, count = batch(directory, specs)
            repairs += count
            for i, key in enumerate(sorted(specs)):
                t, events = trials[key]
                if pos == 0:
                    name = "draft"
                    rows[key].append({})
                    evidence[key].append({})
                    drafts[key] = prefix(events)
                else:
                    rule = RULES[(i + block + pos - 1) % len(RULES)]
                    name = rule["name"]
                    note = (plan["generic"] + " " + rule["rule"]).strip()
                    events = check_review(events, drafts[key], note)
                values = verify_trial(t, events, specs[key], plan, arm, result["tools"])
                if values[6:8] != [0, 0]:
                    raise ValueError("incomplete answer")
                if omission and pos == 0:
                    last = [m for m in drafts[key] if m.get("role") == "assistant"][-1]
                    items = t["answer"].strip().split(",")
                    del items[len(items)//2]
                    answer = ",".join(items)
                    if not values[0] or last["content"] != t["answer"] or not answer or grade(specs[key], answer):
                        raise ValueError("invalid fault")
                    last.clear()
                    last.update(role="assistant", content=answer)
                    values[0] = 0
                rows[key][-1][name] = values[:6] + values[8:]
                evidence[key][-1][name] = coverage(events)
    return dict(plan=plan, result=result, preflight_retries=repairs, rows=rows, coverage=evidence)


def verify(data, omission=False):
    plan, result, rows = data["plan"], data["result"], data["rows"]
    if (plan["k"] != (1 if omission else 3) or plan["rules"] != RULES
            or set(plan["splits"]) != {"dev-review", "dev-transfer"} or verify_specs(plan).keys() != rows.keys()
            or bool(result.get("omission")) != omission or ("omission_source" in plan) != omission
            or len(result["tools"]) != 64 or not plan["generic"].strip()):
        raise ValueError("invalid plan")
    for key, blocks in rows.items():
        if len(blocks) != plan["k"] or len(data["coverage"][key]) != len(blocks):
            raise ValueError("missing repetition")
        for p, evidence in zip(blocks, data["coverage"][key]):
            if set(evidence) != set(ARMS) or any(not 0 <= missing <= hints for hints, missing in evidence.values()):
                raise ValueError("invalid evidence counts")
            if set(p) != set(ARMS) or (omission and p["draft"][0]):
                raise ValueError("invalid arm or fault")
            for name, row in p.items():
                if (len(row) != 7 or any(type(x) is not int or x < 0 for x in row)
                        or row[0] > 1 or row[1] < 1 or row[6] > row[5]
                        or (name != "draft" and (row[1] <= p["draft"][1] or not usage(p["draft"]) <= usage(row)
                            or tokens(usage(row)) <= tokens(usage(p["draft"]))))):
                    raise ValueError("invalid measurements")
    pairs = [p for blocks in rows.values() for p in blocks]
    draft = totals(pairs, "draft")
    paid = Counter() if omission else draft["usage"].copy()
    for name in ARMS[1:]:
        paid.update(totals(pairs, name)["usage"])
        paid.subtract(draft["usage"])
    if draft != result["draft"] or dict(usage=paid, tokens=tokens(paid), units=round(cost(paid), 4)) != result["total"]:
        raise ValueError("wrong shared-prefix accounting")
    for i, control in enumerate(ARMS[:2]):
        saved = result["from_" + control]
        if set(saved) != set(ARMS[i+1:]):
            raise ValueError("missing control")
        for name in saved:
            expected = compare(pairs, control, name)
            if any(not math.isclose(saved[name][k], v, abs_tol=1e-6) for k, v in expected.items()):
                raise ValueError("paired result mismatch")


def report(data):
    for split, keys in {**data["plan"]["splits"], "all": data["rows"]}.items():
        pairs = [p for key in keys for p in data["rows"][key]]
        for name in ARMS:
            r = compare(pairs, "draft", name)
            n = r["passed_after"]
            delta = r["tokens_after"] - r["tokens_before"]
            weighted = r["units_after"]
            charged = r["tokens_after"]
            if data["result"].get("omission"):
                weighted -= r["units_before"]
                charged = delta
            per_pass = f"{weighted/n:.2f}" if n else "n/a"
            print(f"{split:12} {name:7} {n:2}/{len(pairs)} +{r['fixed']} -{r['hurt']} "
                  f"tokens={charged} extra={delta} weighted={weighted:.2f} per_pass={per_pass}")
    print("Paid", data["result"]["total"], "preflight retries", data["preflight_retries"])
    if not data["result"].get("omission"):
        evidence = [p for blocks in data["coverage"].values() for p in blocks]
        print("Drafts with truncation hints", sum(bool(p["draft"][0]) for p in evidence))
        print("Missing tail reads by arm", {a: sum(bool(p[a][1]) for p in evidence) for a in ARMS})


def check_source(saved):
    natural, omitted = saved["natural"], saved["omission"]
    a, b = natural["plan"], omitted["plan"]
    if (dict(a, k=1, omission_source=b.get("omission_source")) != b
            or natural["result"]["tools"] != omitted["result"]["tools"]):
        raise ValueError("changed experiment protocol")
    for key, blocks in natural["rows"].items():
        source = blocks[0]["draft"]
        if not source[0] or omitted["rows"][key][0]["draft"] != [0, *source[1:]]:
            raise ValueError("changed omission prefix")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    saved = read(SAVED)
    check_source(saved)
    for group, folder in (("natural", RUN), ("omission", RUN.with_name("r08-omission"))):
        data = saved[group]
        verify(data, group == "omission")
        if args.verify_runs and collect(folder, group == "omission") != data:
            raise ValueError("local trace mismatch")
        print(group)
        report(data)


if __name__ == "__main__":
    main()
