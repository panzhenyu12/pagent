"""Recompute M3b round 4, separating natural samples from controlled faults."""
import argparse
from collections import Counter
import json
import math
from tempfile import TemporaryDirectory

from build_reconciliation import cases
from compare_review import WEIGHTS, cost, grade, split_trace, tokens
from compare_rg import load_run
from replay_m3b_followup import (RUNS, SIDES, SNAPSHOT, adjudicate, compare,
                                 read, subset, verified_arm)

HERE = RUNS / "r04"
SAVED = SNAPSHOT.with_name("r04.json")


def damaged(text, idx):
    rows = [r.split(":") for r in text.strip().split(",")]
    col = 1 if idx == 0 else 2
    rows[0][col] = str(int(rows[0][col]) + 1)
    if idx == 2:
        rows[1][col] = str(int(rows[1][col]) - 1)
    return ",".join(":".join(r) for r in rows)


def probes():
    folder = HERE / "probe"
    clean, faults = (load_run(folder / d) for d in ("candidate", "faults"))
    specs = {spec["id"]: spec for spec, _ in cases()}
    if clean.keys() != faults.keys() or clean.keys() != {(k, i) for k in specs for i in range(3)}:
        raise ValueError("missing probe")
    rows = []
    for (key, idx), original in sorted(clean.items()):
        spec = specs[key]
        for injected, t in enumerate((original, faults[key, idx])):
            path = (folder / f"faults/t{idx}/traces/{key}_t0.jsonl" if injected else
                    folder / f"candidate/traces/{key}_t{idx}.jsonl")
            draft, before, answer, used, steps, extra = split_trace(
                map(json.loads, path.read_text().splitlines()), spec["prompt"])
            reviewed = draft is not None
            initial = draft if reviewed else answer
            expected = damaged(original["answer"], idx) if injected else original["answer"]
            if (initial != expected or (before or used) != Counter(original["usage"])
                    or not t["diagnostic"] or t["fixture_hash"] != spec["fixture_hash"]
                    or t["harness_fingerprint"] != "a633de73" or t["steps"] != steps
                    or t["answer"] != answer or grade(spec, answer) != t["grade"]["passed"]
                    or used != Counter(t["usage"]) or not math.isclose(cost(used), t["weighted_units"])
                    or grade(spec, initial) == bool(injected) or reviewed != bool(injected and idx != 2)):
                raise ValueError("inconsistent fault or diagnostic trace")
        rows.append(dict(task=key, fault=["count", "subtotal", "offset"][idx],
                         reviewed=reviewed, fixed=grade(spec, answer), extra_tools=extra,
                         original=original["usage"], final=dict(used)))
    return rows


def verify(binary):
    with TemporaryDirectory() as tmp:
        for n in range(1, 5):
            d = RUNS / f"r{n:02d}"
            receipt = read(d / "result.json")
            result = adjudicate(binary, d / "control", d / "candidate", receipt["base"],
                                receipt["changes"]["head"], ["-history", tmp + "/ledger", "-record", d.name])
            if result != receipt["decision"]:
                raise ValueError("selection drift")
    arms = {k: verified_arm(HERE / k) for k in SIDES}
    mentors = {k: read(HERE / (k + ".json"))["usage"] for k in receipt["charges"] if k not in SIDES}
    charges = {**mentors, **{k: v["usage"] for k, v in arms.items()}}
    if (charges != {k: v["usage"] for k, v in receipt["charges"].items()}
            or sum(tokens(v) for v in charges.values()) != receipt["total"]["tokens"]
            or not math.isclose(sum(cost(v) for v in charges.values()), receipt["total"]["units"])
            or result["review"]["triggered"]["pairs"] != arms["candidate"]["hits"]):
        raise ValueError("round ledger mismatch")
    return dict(base=receipt["base"], head=receipt["changes"]["head"], reasons=result["reasons"],
                arms=arms, mentors=mentors, probes=probes())


def metrics(rows, final):
    usage = Counter()
    for row in rows:
        usage.update(row["final" if final else "original"])
    return dict(n=len(rows), passed=sum(r["fixed"] for r in rows) if final else 0, usage=usage)


def report(data):
    a, b = (data["arms"][key] for key in SIDES)
    for arm in (a, b):
        sub = subset(arm, arm["rows"])
        if (arm["hits"] or any(sub[k] != arm[k] for k in ("passed", "n", "hits"))
                or any(sub["usage"][k] != arm["usage"][k] for k in WEIGHTS)):
            raise ValueError("unexpected training exposure or ledger mismatch")
    compare("focused-v2", a, b)
    eligible = ["retry-origin", "retry-boundary", "expiry-cutoff", "shutdown-cutoff"]
    for title, keys in (("eligible", eligible), ("retry-origin", ["retry-origin"])):
        compare(title, subset(a, keys), subset(b, keys))
    print("training decision", data["reasons"])
    rows = data["probes"]
    if (len(rows) != 12 or len({(r["task"], r["fault"]) for r in rows}) != 12
            or any(r["reviewed"] != (r["fault"] != "offset") or
                   not r["reviewed"] and r["original"] != r["final"] for r in rows)):
        raise ValueError("invalid diagnostic groups")
    clean = metrics(rows, False)["usage"]
    print("clean probes", len(rows), "passed, 0 reviews,", tokens(clean), "tokens,", cost(clean), "units")
    for name in ("count", "subtotal", "offset", "triggered", "all faults"):
        group = [r for r in rows if name == r["fault"] or name == "all faults"
                 or name == "triggered" and r["reviewed"]]
        compare(name, metrics(group, False), metrics(group, True))
    # Fault replay carries historical first-pass usage. Only charge it once.
    charges = [a["usage"], b["usage"], *data["mentors"].values(), metrics(rows, True)["usage"]]
    print("mentor tokens", sum(map(tokens, data["mentors"].values())))
    total = sum(map(tokens, charges)), sum(map(cost, charges))
    print(f"total {total[0]} tokens, {total[1]:.1f} units")
    return total


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    saved = read(SAVED)
    if args.verify_runs and verify(args.binary) != saved:
        raise ValueError("local evidence differs from snapshot")
    report(saved)
