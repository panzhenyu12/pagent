"""Reproduce R10 pruning from numeric snapshots, or verify every local trial."""
import argparse
import json
from pathlib import Path
import re

from build_combo_cases import CASES
from prune_reviews import collect, effects, expand, pairs, select
from review_audit import ROOT, compare, read

EXPERIMENT = ROOT / "experiments/m3b-first/r10"
SAVED = EXPERIMENT.with_suffix(".json")
RUN = ROOT.parent / "runs/m3b-first/stability/r10"
PROBES = EXPERIMENT / "probes.json"
RULES = read(EXPERIMENT / "rules.json")
ARMS, MASKS = expand(RULES)
DEV, TRANSFER, PRIOR = "dev-combine", "dev-combine-transfer", "dev-route-transfer"


def check_prior():
    # R9 outputs here are answers to synthetic evaluation fixtures only.
    trials = RUN.with_name("r09") / "b01-p00/trials.jsonl"
    old = read(EXPERIMENT / "prior.json")
    rows = [json.loads(x) for x in trials.read_text().splitlines()]
    if {t["task_id"]: t["answer"] for t in rows if t["task_id"] in old} != old:
        raise ValueError("changed R9 regression drafts")


def local_snapshot():
    check_prior()
    return dict(natural=collect(RUN, RULES), controlled=collect(RUN.with_name("r10-probes"), RULES, PROBES))


def audit(data):
    natural, controlled = data["natural"], data["controlled"]
    if (natural["plan"]["k"] != 3 or set(controlled["plan"]["splits"]) != {DEV, TRANSFER, PRIOR}
            or RULES[3]["rule"] != read(EXPERIMENT.parent / "r09/rules.json")[-1]["rule"]):
        raise ValueError("changed R10 design")
    old = read(EXPERIMENT / "prior.json")
    scripts = read(PROBES)
    if (set(old) != set(controlled["plan"]["splits"][PRIOR])
            or any(scripts[key]["draft"] != text for key, text in old.items())):
        raise ValueError("changed scripted controls")
    return select(natural, controlled, RULES, PROBES, DEV, TRANSFER)


def interactions(group):
    """Second differences of matched pass counts, conditional on evidence."""
    scores = {name: sum(p[name][0] for p in group) for name in MASKS}
    return {
        "without_evidence": scores["fields-state"] - scores["fields"] - scores["state"] + scores["generic"],
        "with_evidence": scores["fields-state-evidence"] - scores["fields-evidence"]
                         - scores["state-evidence"] + scores["evidence"],
    }


def summary(group, name):
    m = compare(group, "draft", name)
    errors = len(group) - m["passed_before"]
    good = m["passed_after"]
    return dict(passed=good, n=len(group), fixed=m["fixed"], hurt=m["hurt"],
                errors=errors, tokens=m["tokens_after"], units=m["units_after"],
                per_pass=round(m["units_after"]/good, 2) if good else None)


def fault_groups(controlled):
    """Keep newly constructed mistakes apart from prior failures and clean controls."""
    groups = {name: [] for name in ("fields", "state", "both", "clean", "prior_wrong", "prior_clean")}
    for key, *_, fault in CASES:
        [row] = controlled["rows"][key]
        if row["draft"][0] != int(fault == "clean"):
            raise ValueError("unexpected synthetic fault")
        groups[fault].append(row)
    for row in pairs(controlled, PRIOR):
        groups["prior_clean" if row["draft"][0] else "prior_wrong"].append(row)
    if any(len(rows) != 2 for rows in groups.values()):
        raise ValueError("changed control mix")
    return groups


def show(title, group, details):
    print(title)
    for name in ["draft", *MASKS]:
        m = summary(group, name)
        rate = "n/a" if not m["errors"] or name == "draft" else f"{m['fixed']}/{m['errors']}"
        print(f"{name:23} {m['passed']:2}/{m['n']} fixes={rate} hurt={m['hurt']} "
              f"tokens={m['tokens']} weighted={m['units']:.1f} per_pass={m['per_pass']}")
    print("fields x state", interactions(group))
    if details:
        for factor, changes in effects(group, MASKS).items():
            for subset, change in changes.items():
                print(f"  {subset} + {factor} gained {change['gained']} lost {change['lost']} "
                      f"delta_tokens {change['tokens']:+} delta_units {change['units']:+.1f}")


def leave_one_out(natural):
    """Check the F+S comparison after dropping all repetitions of each task."""
    rows = natural["rows"]
    for omitted in sorted(rows):
        group = [p for key, blocks in rows.items() if key != omitted for p in blocks]
        d = compare(group, "generic", "fields-state")
        before, after = d["passed_before"], d["passed_after"]
        ratio = d["units_after"] * before / (d["units_before"] * after) if before and after else None
        yield omitted, after - before, ratio


def report(data, result, details=False):
    for section in ("natural", "controlled"):
        d = data[section]
        show(section, pairs(d), details)
        for split in d["plan"]["splits"]:
            show(section+" / "+split, pairs(d, split), False)
        print("Paid", d["result"]["total"])
    if details:
        for task, delta, ratio in leave_one_out(data["natural"]):
            change = "n/a" if ratio is None else f"{ratio-1:+.2%}"
            print(f"generic -> fields-state without {task}: passes {delta:+} cost/pass {change}")
    groups = fault_groups(data["controlled"])
    print("Correct out of two per condition", *groups)
    for name in ("draft", *MASKS):
        print(name, *(sum(p[name][0] for p in rows) for rows in groups.values()))
    for name, decision in result["decisions"].items():
        print(name, decision["status"], *decision["reasons"], "covered_by", decision["covered_by"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    parser.add_argument("--details", action="store_true", help="show all marginal effects and task sensitivity")
    parser.add_argument("--export", type=Path, help="rebuild the snapshot and selection in a new directory")
    args = parser.parse_args()
    if args.export:
        data = local_snapshot()
        result = audit(data)
        text = json.dumps(data, ensure_ascii=False, indent=2)
        compact = re.sub(r"\[\s*\d+(?:,\s*\d+)+\s*\]", lambda m: json.dumps(json.loads(m[0])), text)
        if json.loads(compact) != data:
            raise ValueError("snapshot changed")
        args.export.mkdir(parents=True, exist_ok=False)
        (args.export / "r10.json").write_text(compact+"\n")
        for name, value in (("decisions", result["decisions"]), ("next", result["next_rules"])):
            (args.export / (name+".json")).write_text(json.dumps(value, ensure_ascii=False, indent=2)+"\n")
    else:
        data = read(SAVED)
        result = audit(data)
        if (result["decisions"] != read(EXPERIMENT / "decisions.json")
                or result["next_rules"] != read(EXPERIMENT / "next.json")):
            raise ValueError("changed pruning decisions or shortlist")
        if args.verify_runs and data != local_snapshot():
            raise ValueError("raw trace mismatch")
    report(data, result, args.details)


if __name__ == "__main__":
    main()
