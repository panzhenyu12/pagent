"""Recheck M3b rounds 2–3 and the independent replication of round 1."""
import argparse
from collections import Counter
import json
import math
import subprocess
from tempfile import TemporaryDirectory

from compare_rg import load_run
from compare_review import ROOT, WEIGHTS, cost, grade, tokens
from diagnose_retry_origin import RUNS, failures

SNAPSHOT = ROOT / "experiments/m3b-first/followup.json"
SIDES = ("control", "candidate")


def read(path):
    return json.loads(path.read_text())


def verified_arm(folder, audit=False):
    split = ROOT / ("heldout" if audit else "focused-v2")
    specs = {p.stem: read(p) for p in split.glob("*.json")}
    trials = load_run(folder)
    if trials.keys() != {(key, i) for key in specs for i in range(3)}:
        raise ValueError("expected all trials")
    by_task = {}
    usage = Counter()
    passed = hits = 0
    for (task, idx), trial in sorted(trials.items()):
        events = list(map(json.loads, (folder / "traces" / f"{task}_t{idx}.jsonl").read_text().splitlines()))
        answers = [e["turn"].get("answer", "") for e in events if e.get("turn")]
        if answers != [trial.get("answer", "")] or any(e.get("hook_failure") for e in events):
            raise ValueError("trial answer or hook mismatch")
        billed = Counter()
        notes = 0
        for e in events:
            if step := e.get("step"):
                if (step["provider"], step["model"], step["thinking"], step["max_tokens"]) != (
                        "openai_responses", "deepseek-flash", "high", 8192):
                    raise ValueError("different policy")
                billed.update(step["usage"])
            if e.get("origin") == "hook":
                if e.get("origin_subtype") != "before_model" or notes or billed:
                    raise ValueError("unexpected intervention")
                notes += 1
        spec = specs[task]
        ok = grade(spec, trial.get("answer", ""))
        if (trial["grade"]["score"] != int(ok) or bool(trial.get("diagnostic")) != audit
                or trial.get("fixture_hash") != spec.get("fixture_hash")
                or billed != Counter(trial["usage"]) or not math.isclose(cost(billed), trial["weighted_units"])):
            raise ValueError("grade, fixture or trace mismatch")
        passed += int(ok)
        usage.update(billed)
        hits += notes
        if not audit:
            by_task.setdefault(task, []).append([int(ok), notes, *(billed[k] for k in WEIGHTS)])
    return {"passed": passed, "n": len(trials), "usage": dict(usage), "hits": hits, "rows": by_task}


def adjudicate(binary, left, right, base, head, extra=()):
    args = [binary, "readjudicate", "-incumbent", left / "trials.jsonl",
            "-candidate", right / "trials.jsonl", "-base", base, "-head", head, *extra]
    return json.loads(subprocess.check_output(args))["decision"]


def verify(binary):
    data = {"arms": {}, "rounds": {}}
    with TemporaryDirectory() as tmp:
        for name in ("r01", "r02", "r03"):
            d = RUNS / name
            receipt = read(d / "result.json")
            decision = adjudicate(binary, d / "control", d / "candidate", receipt["base"], receipt["changes"]["head"],
                                  ["-history", tmp + "/ledger.jsonl", "-record", name])
            if decision != receipt["decision"]:
                raise ValueError("adjudication drift")
            if name == "r01":
                continue
            costs = {}
            for side in SIDES:
                arm = verified_arm(d / side)
                if arm["hits"] != (receipt.get("hook_trials", 0) if side == "candidate" else 0):
                    raise ValueError("exposure mismatch")
                data["arms"][name + "/" + side] = arm
                costs[side] = arm["usage"]
            audit = {}
            if decision["accepted"]:
                for side, field in zip(SIDES, ("before", "after")):
                    key = "audit-" + side
                    arm = verified_arm(d / key, True)
                    if arm["passed"] / arm["n"] != receipt["audit"][field]:
                        raise ValueError("audit mismatch")
                    costs[key] = arm["usage"]
                    audit[side] = arm
            mentor = {}
            for f in [d / "analysis.json", *sorted(d.glob("proposal-*.json")), *sorted(d.glob("critic-*.json"))]:
                mentor[f.stem] = costs[f.stem] = read(f)["usage"]
            if {k: v["usage"] for k, v in receipt["charges"].items()} != costs:
                raise ValueError("wrong stage charges")
            if (sum(tokens(u) for u in costs.values()) != receipt["total"]["tokens"]
                    or not math.isclose(sum(cost(u) for u in costs.values()), receipt["total"]["units"])):
                raise ValueError("wrong round total")
            data["rounds"][name] = dict(outcome=receipt["outcome"], reasons=decision["reasons"],
                                        mentor=mentor, audit=audit)
    original = RUNS / "stability/original"
    data["arms"]["repeat"] = verified_arm(original)
    first = read(RUNS / "r01/result.json")
    repeat = adjudicate(binary, original, RUNS / "r02/control", first["base"], first["changes"]["head"])
    if read(RUNS / "r02/result.json")["base"] != first["changes"]["head"]:
        raise ValueError("replication did not use the round-one winner")
    data["repeat_reasons"] = repeat["reasons"]
    return data


def subset(arm, tasks):
    rows = [r for k in tasks for r in arm["rows"][k]]
    usage = {name: sum(row[i + 2] for row in rows) for i, name in enumerate(WEIGHTS)}
    return dict(passed=sum(row[0] for row in rows), n=len(rows), usage=usage, hits=sum(r[1] for r in rows))


def compare(label, a, b):
    if a["n"] != b["n"]:
        raise ValueError("unbalanced trial counts")
    x, y = a["usage"], b["usage"]
    print(f"{label:15} {a['passed']} -> {b['passed']}/{a['n']}, "
          f"tokens {tokens(x)} -> {tokens(y)} ({tokens(y)/tokens(x)-1:+.2%}), "
          f"weighted {cost(x):.1f} -> {cost(y):.1f} ({cost(y)/cost(x)-1:+.2%})")


def report(data):
    arms = data["arms"]
    for arm in arms.values():
        subtotal = subset(arm, arm["rows"])
        if (any(subtotal[k] != arm[k] for k in ("passed", "n", "hits")) or
                any(subtotal["usage"][k] != arm["usage"][k] for k in WEIGHTS)):
            raise ValueError("bad subtotal")
    compare("replication", arms["repeat"], arms["r02/control"])
    print("replication", data["repeat_reasons"])
    first = read(SNAPSHOT.with_name("round.json"))
    # The second round control does double duty. Include it only once in the ledger.
    pooled = []
    for i, (side, key) in enumerate(zip(SIDES, ("repeat", "r02/control"))):
        wins = sum(row[1] for rows in first["training"].values() for row in rows[3*i:3*i+3])
        combined = Counter(first["usage"][side]) + Counter(arms[key]["usage"])
        pooled.append(dict(n=36, passed=wins + arms[key]["passed"], usage=combined))
    compare("both batches", *pooled)
    billed = [arm["usage"] for arm in arms.values()]
    for name, r in data["rounds"].items():
        a, b = (arms[name + "/" + side] for side in SIDES)
        compare(name, a, b)
        compare("replay pair", subset(a, ["replay-first", "replay-last"]), subset(b, ["replay-first", "replay-last"]))
        print(name, r["outcome"], r["reasons"], "mentor tokens", sum(map(tokens, r["mentor"].values())))
        billed.extend(r["mentor"].values())
        if r["audit"]:
            compare(name + " audit", *(r["audit"][side] for side in SIDES))
            billed.extend(v["usage"] for v in r["audit"].values())
        if name == "r03":
            targets = {key for key, rows in b["rows"].items() if any(row[1] for row in rows)}
            if b["hits"] != 3 * len(targets) or not targets:
                raise ValueError("expected complete exposure per targeted task")
            for label, keys in (("hook active", targets), ("hook inactive", b["rows"].keys() - targets),
                                ("retry-origin", ["retry-origin"])):
                compare(label, subset(a, keys), subset(b, keys))
    print(f"new use including replication {sum(map(tokens, billed))} tokens, {sum(map(cost, billed)):.1f} units")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    saved = read(SNAPSHOT)
    if args.verify_runs:
        if verify(args.binary) != saved:
            raise ValueError("local evidence differs from snapshot")
        for name, i, evidence in failures():
            print(name, i, evidence)
    report(saved)
