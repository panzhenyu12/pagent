"""Offline adjudication from redacted training rows and aggregate holdout receipts."""
import argparse
from collections import Counter
import json
import math
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

from build_stability import CASES, TRAIN, SEALED
from compare_review import ROOT, WEIGHTS, cost, tokens
from replay_confirm import check_cost
from replay_m3b_r09 import draft_input
from replay_m3c import replay as detect
from replay_outcomes import classify, expected_ids, ERRORS, KINDS, SIGNALS
from review_audit import batch, read

SAVED = ROOT/"experiments/m3-stability/results.json"
HOME = ROOT.parent/"runs/confirm-review/line-proof"
ARMS = ("draft", "prior", "located")
FIELDS = (*WEIGHTS, "reasoning")


def collect_rows(index, k):
    specs = {s.stem: read(s) for s in (ROOT/TRAIN).glob("*.json")}
    oracle = expected_ids([(*case, None) for case in CASES])
    rows = {key: [] for key in sorted(specs)}
    checks = []
    for rep in range(1, k+1):
        trials = {}
        for side in ARMS:
            folder = HOME/f"b{index:02}-train-k{rep:02}-{side}"
            keys = specs
            if side != "draft":
                keys = {json.loads(s)["task_id"]: None for s in (folder/"trials.jsonl").read_text().splitlines()} if folder.exists() else {}
            trials[side] = batch(folder, keys)[0] if keys else {}
        if trials["prior"].keys() != trials["located"].keys() or not trials["prior"].keys() <= specs.keys():
            raise ValueError("different review subsets")
        for key in rows:
            item = {}
            for side in ARMS:
                if key not in trials[side]:
                    continue
                t, events = trials[side][key]
                kind, _ = classify(t["answer"], oracle[key], t["grade"]["passed"])
                item[side] = [kind, int(t.get("stopped_by_guard", False)), *(t["usage"][f] for f in FIELDS)]
                if side == "located":
                    pos, = [i for i, e in enumerate(events) if e.get("origin") == "hook"]
                    item["hint"] = "CSV source lines " in events[pos]["message"]["content"]
                    item["reads"] = sum(len(e.get("message", {}).get("tool_results", [])) for e in events[pos+1:])
            # Recheck the final list against only the tools seen before the first review.
            # No subsequent reads, labels, fixture contents or task IDs enter the detector.
            draft, prefix = trials["draft"][key]
            final = trials["located"].get(key, (draft, None))[0]
            checks.append((item, draft_input(prefix, final["answer"])))
            rows[key].append(item)
    signals = detect([q for _, q in checks], "outcome-pages")
    for (item, _), reasons in zip(checks, signals, strict=True):
        if reasons:
            if "located" not in item or set(reasons) - SIGNALS:
                raise ValueError("unexpected post-review signal")
            item["residual"] = reasons
    return rows


def collect(binary):
    proof = json.loads(subprocess.check_output([binary, "confirm-review", "-name", HOME.name, "-verify-only"]))
    plan = read(HOME/"manifest.json")
    if (plan["Train"] != TRAIN or plan["Audit"] != SEALED or
            plan["Rules"] != read(ROOT/"experiments/m3-outcomes/located.json")):
        raise ValueError("changed contrast")
    options = plan["Options"]
    return dict(engine=plan["Engine"], fingerprint=plan["Fingerprint"], suites=plan["Suites"], provider=plan["Provider"], model=plan["Model"],
                config={s: options[s] for s in ("thinking", "k", "max_steps", "max_repeat", "max_tokens",
                                                "task_budget", "limit", "concurrency", "heldout_split")},
                result=proof, training=[collect_rows(i, options["k"]) for i in (1, 2)])


def unpack(row, side):
    kind, guard, *values = row.get(side, row["draft"])
    u = dict(zip(FIELDS, values, strict=True))
    if guard not in (0, 1) or kind not in KINDS or min(values) < 0 or u["reasoning"] > u["output"]:
        raise ValueError("invalid training row")
    return kind, u


def verify_training(binary, data, rows, receipt):
    cfg = data["config"]
    tasks = {s.stem: read(s) for s in (ROOT/TRAIN).glob("*.json")}
    if tasks.keys() != rows.keys() or any(len(v) != cfg["k"] for v in rows.values()):
        raise ValueError("incomplete training")
    flat = [r for reps in rows.values() for r in reps]
    if (any(set(r) not in ({"draft"}, {*ARMS, "hint", "reads"}, {*ARMS, "hint", "reads", "residual"})
            or set(r.get("residual", [])) - SIGNALS for r in flat)
            or sum("located" in r for r in flat) != receipt["triggered"]):
        raise ValueError("wrong trigger count")
    if sum(r[k][1] for r in flat for k in ARMS if k in r) != receipt.get("guard_stops", 0):
        raise ValueError("wrong guard count")
    used = {side: Counter() for side in ARMS}
    with TemporaryDirectory() as tmp:
        args = [binary, "readjudicate"]
        for side, flag in zip(ARMS, (None, "-incumbent", "-candidate"), strict=True):
            path = Path(tmp)/side
            with path.open("w") as f:
                for key, reps in rows.items():
                    for i, row in enumerate(reps):
                        kind, u = unpack(row, side)
                        used[side].update(u)
                        passed = kind == "correct"
                        print(json.dumps(dict(schema_version=1, task_id=key, trial_idx=i, validity="ok",
                                              fixture_hash=tasks[key]["fixture_hash"], policy_provider=data["provider"],
                                              policy_model=data["model"], thinking=cfg["thinking"],
                                              harness_fingerprint=data["fingerprint"],
                                              grade=dict(score=int(passed), passed=passed), usage=u, weighted_units=cost(u))), file=f)
            if flag:
                args += [flag, path]
        decision = json.loads(subprocess.check_output(args))["decision"]
    if decision != receipt["decision"]:
        raise ValueError("changed training verdict")
    check_cost(receipt["paid"], used["prior"] + used["located"] - used["draft"])
    correct = {"correct", "duplicate", "presentation"}
    for side in ARMS[1:]:
        pair = receipt[side]
        changes = [(r["draft"][0], unpack(r, side)[0]) for r in flat]
        content = dict(errors=sum(a in ERRORS for a, _ in changes),
                       repaired=sum(a in ERRORS and b in correct for a, b in changes),
                       regressions=sum(a in correct and b in ERRORS for a, b in changes),
                       unparsed=sum(a == "unknown" for a, _ in changes))
        if (content != receipt[side+"_content"] or pair["passed_before"] != sum(a == "correct" for a, _ in changes)
                or pair["fixed"] != sum(a != "correct" and b == "correct" for a, b in changes)
                or pair["hurt"] != sum(a == "correct" and b != "correct" for a, b in changes)
                or any(tokens(used[k]) != pair["tokens_"+label] or not math.isclose(cost(used[k]), pair["units_"+label])
                       for k, label in (("draft", "before"), (side, "after")))):
            raise ValueError("training changes mismatch")


def check_stage(m, n, stage):
    a, b = m["prior"], m["located"]
    for p in (a, b):
        if (n <= 0 or min(p["fixed"], p["hurt"]) < 0 or not 0 <= p["passed_before"] <= n
                or not 0 <= p["passed_after"] <= n or p["pairs"] != n or p["passed_after"] != p["passed_before"] + p["fixed"] - p["hurt"]
                or not 0 <= p["fixed"] + p["hurt"] <= m["triggered"] <= n):
            raise ValueError("invalid pair counts")
    if (any(a[k] != b[k] for k in ("tokens_before", "units_before", "passed_before"))
            or any(not math.isclose(m["paid"][k], a[k+"_after"] + b[k+"_after"] - a[k+"_before"])
                   for k in ("units", "tokens"))):
        raise ValueError("draft not shared")
    if stage == "train":
        d = m["decision"]
        c = m["located_content"]
        return not m.get("guard_stops") and d["accepted"] and not d["diagnostic"] and c["repaired"] > c["regressions"]
    audit = m["audit"]
    allowed = {"prior", "located", "triggered", "paid", "audit"}
    if "guard_stops" in m:
        allowed.add("guard_stops")
    if stage == "scoped":
        allowed.update(("prior_content", "located_content"))
    if (set(m) != allowed or set(audit) != {"pairs", "before", "after", "pass"} or audit["pairs"] != n
            or not math.isclose(audit["before"], a["passed_after"]/n)
            or not math.isclose(audit["after"], b["passed_after"]/n)
            or audit["pass"] and audit["after"] < audit["before"]):
        raise ValueError("invalid sealed audit")
    if stage == "scoped":
        x, y = m["prior_content"], m["located_content"]
        if (x["errors"] != y["errors"] or x["unparsed"] != y["unparsed"]
                or any(min(c.values()) < 0 or c["errors"] + c["unparsed"] > n or c["repaired"] > c["errors"]
                       or c["repaired"] + c["regressions"] > m["triggered"] for c in (x, y))):
            raise ValueError("inconsistent content counts")
        if not m["triggered"] or y["repaired"]-y["regressions"] < x["repaired"]-x["regressions"]:
            return False
    return not m.get("guard_stops") and audit["pass"]


def replay(binary, data):
    result, cfg = data["result"], data["config"]
    total = Counter()
    passed = True
    for first, block, rows in zip(ARMS[1:], result["blocks"], data["training"], strict=True):
        if block["first"] != first or block["paid"]["units"] > cfg["limit"]:
            raise ValueError("wrong order or budget")
        verify_training(binary, data, rows, block["train"])
        flat = [r for reps in rows.values() for r in reps]
        print("training residuals", dict(Counter(
            (r.get("residual", ["no signal"])[0], unpack(r, "located")[0]) for r in flat)),
            "passes counting forced finishes as failures",
            [sum(unpack(r, s)[0] == "correct" and not r.get(s, r["draft"])[1] for r in flat) for s in ARMS])
        used = Counter()
        for stage, split in (("train", TRAIN), ("scoped", SEALED), ("general", cfg["heldout_split"])):
            m = block[stage]
            n = len(list((ROOT/split).glob("*.json"))) * cfg["k"]
            passed &= check_stage(m, n, stage)
            check_cost(m["paid"], Counter(m["paid"]["usage"]))
            used.update(m["paid"]["usage"])
            a, b = m["prior"], m["located"]
            print(first, stage, n, "passes", a["passed_before"], a["passed_after"], b["passed_after"],
                  "tokens", a["tokens_before"], a["tokens_after"], b["tokens_after"],
                  "guard stops", m.get("guard_stops", 0), "triggered", m["triggered"],
                  "selection" if stage == "train" else "audit",
                  m["decision"]["reasons"] if stage == "train" else m["audit"]["pass"],
                  "content", *(m.get(s+"_content", {}) for s in ARMS[1:]))
        check_cost(block["paid"], used)
        total.update(used)
    check_cost(result["total"], total)
    if passed != result["stable"]:
        raise ValueError("stability verdict mismatch")
    print("stable", passed, "paid tokens", tokens(total), "weighted", cost(total))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--export", type=Path)
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    data = collect(args.binary) if args.export else read(SAVED)
    replay(args.binary, data)
    if args.verify_runs and data != collect(args.binary):
        raise ValueError("snapshot differs from local run")
    if args.export:
        args.export.write_text(json.dumps(data, ensure_ascii=False, indent=2)+"\n")
