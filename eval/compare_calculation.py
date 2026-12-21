"""Offline checks for RSI 02. References never enter the policy or its tools."""
import argparse
from collections import Counter
import csv
import json
import math
from pathlib import Path
import re

from compare_rg import FOCUSED, load_run, measure, source_lines

TARGETS = {"retry-ledger", "replay-series"}


def ledger(edge, hops, include_429=False):
    latest = {}
    for tenant, rid, seq, env, status in sorted(edge, key=lambda row: row[2]):
        latest[tenant, rid] = seq, env, status
    costs = {}
    for tenant, rid, seq, hop, cost in sorted(hops, key=lambda row: row[3]):
        costs[tenant, rid, seq] = cost
    return {(t, r): costs[t, r, seq] for (t, r), (seq, env, code) in latest.items()
            if env == "prod" and (500 <= code < 600 or (include_429 and code == 429))}


def totals(costs):
    counts, sums = Counter(), Counter()
    for (tenant, _), value in costs.items():
        counts[tenant] += 1
        sums[tenant] += value
    return ",".join(f"{k}:{counts[k]}:{sums[k]}" for k in sorted(counts))


def replay(events, base):
    active = {}
    for seq, author, patch, change in sorted(events):
        if author == "bot" and change == "release":
            continue
        if change == "revert":
            active.pop(patch, None)
        else:
            active.setdefault(patch, seq)
    return [f"{p}@{seq}" for p, seq in sorted(active.items(), key=lambda x: x[1]) if p not in base]


def rows(path, types):
    with path.open(newline="") as f:
        reader = csv.reader(f)
        next(reader)
        return [tuple(fn(v) for fn, v in zip(types, row, strict=True)) for row in reader]


def references(specs):
    def root(task):
        return FOCUSED / specs[task]["fixture_dir"]

    d = root("retry-ledger")
    edge = rows(d / "edge.csv", (str, str, int, str, int))
    hops = rows(d / "hops.csv", (str, str, int, int, int))
    costs = ledger(edge, hops)
    with_429 = ledger(edge, hops, include_429=True)
    # A matching counterfactual is evidence of a possible mechanism only.
    alternatives = {totals(with_429): [f"include {len(with_429)-len(costs)} final 429s"]}
    for key, cost in costs.items():
        partial = totals({k: v for k, v in costs.items() if k != key})
        alternatives.setdefault(partial, []).append(f"omit {'/'.join(key)} ({cost})")
    d = root("replay-series")
    events = rows(d / "history.csv", (int, str, str, str))
    base = set((d / "base.txt").read_text().splitlines())
    expected = {"retry-ledger": totals(costs), "replay-series": ",".join(replay(events, base))}
    for task, answer in expected.items():
        if not re.fullmatch(specs[task]["grader"]["answer_regex"][0], answer):
            raise ValueError(f"{task} independent reference disagrees with the frozen grader")
    return expected, alternatives


def differences(expected, actual):
    actual = actual.strip()
    issues = ["separator"] if "，" in actual else []
    want, got = expected.split(","), actual.replace("，", ",").split(",")
    issues += [f"missing {v}" for v in (Counter(want) - Counter(got)).elements()]
    issues += [f"extra {v}" for v in (Counter(got) - Counter(want)).elements()]
    if want != got and Counter(want) == Counter(got):
        issues.append("order")
    return issues


def analyze(folder, specs, expected, alternatives):
    trials = load_run(folder)
    if set(trials) != {(task, i) for task in specs for i in range(3)}:
        raise ValueError(f"{folder} needs all three trials of each frozen task")
    fingerprints = {t["harness_fingerprint"] for t in trials.values()}
    if len(fingerprints) != 1:
        raise ValueError("Mixed harnesses within a run")
    print(folder, "harness", fingerprints.pop())
    groups = {task: Counter() for task in specs}
    for task, spec in specs.items():
        source = source_lines(spec)
        for i in range(3):
            t = trials[task, i]
            if t["fixture_hash"] != spec["fixture_hash"] or t.get("temperature") is not None:
                raise ValueError(f"{task} unexpected fixture or temperature")
            metrics = measure(folder, t, source, spec["prompt"])
            u = t["usage"]
            units = u["uncached_input"] + .2*u["cache_read"] + 1.25*u["cache_write"] + 4*u["output"]
            if not math.isclose(units, metrics["units"]):
                raise ValueError("Unexpected usage weights")
            groups[task].update(metrics)
            match = re.fullmatch(spec["grader"]["answer_regex"][0], t["answer"]) is not None
            if match != t["grade"]["passed"] or float(match) != t["grade"]["score"]:
                raise ValueError(f"{task} t{i} recorded grade differs from the frozen grader")
            if task not in expected:
                continue
            issues = differences(expected[task], t["answer"])
            if (not issues) != t["grade"]["passed"]:
                raise ValueError(f"{task} t{i} frozen grade mismatch")
            if issues:
                print(f"  {task} t{i}:", ", ".join(issues))
                if task == "retry-ledger":
                    for cause in alternatives.get(t["answer"].strip().replace("，", ","), []):
                        print("    consistent with:", cause)
    groups["targets"] = sum((groups[t] for t in TARGETS), Counter())
    groups["other"] = sum((groups[t] for t in specs.keys() - TARGETS), Counter())
    groups["all"] = groups["targets"] + groups["other"]
    return trials, groups


def pool(folders, specs, expected, alternatives):
    trials, groups = {}, {}
    for repeat, folder in enumerate(folders):
        batch, stats = analyze(folder, specs, expected, alternatives)
        for (task, i), trial in batch.items():
            trials[task, 3*repeat+i] = trial
        for key, value in stats.items():
            groups.setdefault(key, Counter()).update(value)
        print("  passed", stats["all"]["passed"], "of 18, targets", stats["targets"]["passed"], "of 6")
    if len({t["harness_fingerprint"] for t in trials.values()}) != 1:
        raise ValueError("Cannot pool different harnesses")
    return trials, groups


def main(args):
    if len(args.control) != len(args.candidate):
        raise ValueError("Use an equal number of complete batches per arm")
    folders = args.control + args.candidate
    if len({d.resolve() for d in folders}) != len(folders):
        raise ValueError("Refusing to count the same run twice")
    specs = {p.stem: json.loads(p.read_text()) for p in sorted(FOCUSED.glob("*.json"))}
    expected, alternatives = references(specs)
    a, before = pool(args.control, specs, expected, alternatives)
    b, after = pool(args.candidate, specs, expected, alternatives)
    policies = {(t["policy_provider"], t["policy_model"]) for arm in (a, b) for t in arm.values()}
    if len(policies) != 1:
        raise ValueError("Cannot compare different policies")
    flips = Counter(int(b[k]["grade"]["passed"]) - int(a[k]["grade"]["passed"]) for k in a)
    print("Paired gains", flips[1], "losses", flips[-1], "unchanged", flips[0])
    print("task | passed, full, mean tokens, mean weighted units (control then candidate) | change")
    for task, x in before.items():
        y = after[task]
        n = x["trials"]
        cells = [f"{g['passed']}/{n}, {g['full']}/{n}, {g['tokens']/n:,.1f}, {g['units']/n:,.1f}"
                 for g in (x, y)]
        print(task, *cells, f"tokens {y['tokens']/x['tokens']-1:+.2%}, units {y['units']/x['units']-1:+.2%}", sep=" | ")
        if task in ("targets", "other", "all"):
            for g in (x, y):
                print(" ", {k: round(g[k], 2) for k in
                      ("uncached_input", "cache_read", "cache_write", "output", "reasoning", "tokens", "units")})
    # Optional minimal input for the existing rsi calibrate implementation.
    # Keep the four original traces and trial indices untouched.
    if args.control_scores:
        with args.control_scores.open("x") as out:
            for (task, i), t in sorted(a.items()):
                row = {"task_id": task, "trial_idx": i, "validity": t["validity"],
                       "grade": {"passed": t["grade"]["passed"], "score": t["grade"]["score"]}}
                print(json.dumps(row), file=out)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--control", type=Path, nargs="+", required=True)
    parser.add_argument("--candidate", type=Path, nargs="+", required=True)
    parser.add_argument("--control-scores", type=Path, help="new JSONL path for pooled control calibration")
    main(parser.parse_args())
