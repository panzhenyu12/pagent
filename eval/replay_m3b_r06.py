"""Reproduce skill selection and the separate transfer comparison."""
import argparse
from collections import Counter
from hashlib import sha256
import math
import subprocess
from pathlib import Path

from compare_rg import load_run
from compare_review import ROOT, WEIGHTS, cost, tokens
from replay_m3b_followup import RUNS, SIDES, SNAPSHOT, adjudicate, compare, read
from replay_pairs import arm, history, report_pairs, total

SAVED = SNAPSHOT.with_name("r06.json")
SKILLS = SAVED.parent / "r06"


def prior_failures(folder, n, tasks):
    counts = {k: Counter() for k in sorted(tasks)}
    for idx in range(1, n):
        result = read(folder.parent / f"r{idx:02d}" / "result.json")
        decision = result["decision"]
        if decision["diagnostic"] or decision["comparison"]["invalid"]:
            continue
        for t in decision["comparison"]["task_deltas"]:
            if t["task_id"] not in counts or not t["paired_trials"]:
                continue
            tally = counts[t["task_id"]]
            tally["rounds"] += 1
            tally["control_missed_in_rounds"] += int(t["incumbent_score"] < 1)
            tally["candidate_missed_in_rounds"] += int(t["candidate_score"] < 1)
            tally["regressed_in_rounds"] += int(t["delta_score"] < 0)
    expected = [dict(alias=f"T{i:02d}", **v) for i, v in enumerate(counts.values(), 1) if v]
    if expected != read(folder / "recurrence.json"):
        raise ValueError("recurrence mismatch")
    return {k: dict(v) for k, v in counts.items()}


def stress_report(binary, folder, manifest, seed_rev, head):
    split = "skill-stress"
    specs = {s["id"]: s for s in map(read, (ROOT / split).glob("*.json"))}
    arms = {side: arm(folder / ("stress-" + side), specs, manifest, side != "control",
                      tool="read_skill", diagnostic=True) for side in (*SIDES, "seed")}
    evidence = {}
    for side, rev in (("candidate", head), ("seed", seed_rev)):
        decision = adjudicate(binary, folder / "stress-control", folder / ("stress-" + side),
                               manifest["Base"], rev, ["-diagnostic"])
        if decision["accepted"] or not decision["diagnostic"] or decision["comparison"]["invalid"]:
            raise ValueError("invalid stress comparison")
        evidence[side] = decision["skill"]
    return dict(split=split, k=manifest["Options"]["k"], arms=arms, evidence=evidence)


def verify(binary, folder):
    manifest, opt, r, train = history(binary, folder)
    if r["options"] != opt or manifest["Base"] != r["base"]:
        raise ValueError("inconsistent manifest")
    head = r["changes"]["head"]
    probe = adjudicate(binary, folder / "transfer-control", folder / "transfer-candidate",
                       r["base"], head, ["-diagnostic"])
    if probe != r["transfer"] or probe["accepted"] or not probe["diagnostic"]:
        raise ValueError("diagnostic replay drift")
    reports, costs = {}, {}
    for name, prefix, split, decision in [("training", "", opt["split"], train),
                                          ("transfer", "transfer-", opt["transfer_split"], probe)]:
        specs = {s["id"]: s for s in map(read, (ROOT / split).glob("*.json"))}
        arms = {}
        for side in SIDES:
            stage = prefix + side
            arms[side] = arm(folder / stage, specs, manifest, side == "candidate",
                             tool="read_skill", diagnostic=bool(prefix))
            costs[stage] = total(sum(arms[side].values(), []))["usage"]
        reports[name] = dict(split=split, k=opt["k"], arms=arms, tool=decision["skill"])
    recurrence = prior_failures(folder, opt["round"], reports["training"]["arms"]["control"])
    # Preserve only aggregates for a sealed veto, if it ran.
    audit = {}
    if r.get("audit"):
        for side, label in zip(SIDES, ("before", "after")):
            stage = "audit-" + side
            trials = list(load_run(folder / stage).values())
            if (not all(t["diagnostic"] for t in trials) or len(trials) != r["audit"]["pairs"]
                    or sum(t["grade"]["passed"] for t in trials) / len(trials) != r["audit"][label]):
                raise ValueError("inconsistent sealed audit")
            audit[side] = costs[stage] = {k: sum(t["usage"][k] for t in trials) for k in WEIGHTS}
    mentors = {p.stem: read(p)["usage"] for p in [folder / "analysis.json", *sorted(folder.glob("proposal-*.json")),
                                                *sorted(folder.glob("critic-*.json"))]}
    costs.update(mentors)
    if (costs.keys() != r["charges"].keys() or
            any(u[k] != r["charges"][s]["usage"][k] for s, u in costs.items() for k in WEIGHTS)):
        raise ValueError("stage costs do not match receipt")
    # A separate diagnostic changes only the body, retaining the same catalog
    # and read tool. Do not charge this optional comparison to the original run.
    seed_rev = subprocess.check_output(["git", "-C", folder / "seed-tree", "rev-parse", "HEAD"], text=True).strip()
    seed_decision = adjudicate(binary, folder / "transfer-control", folder / "transfer-seed",
                               r["base"], seed_rev, ["-diagnostic"])
    if seed_decision["accepted"] or not seed_decision["diagnostic"] or seed_decision["comparison"]["invalid"]:
        raise ValueError("invalid seed comparison")
    seed_specs = {s["id"]: s for s in map(read, (ROOT / opt["transfer_split"]).glob("*.json"))}
    seed_rows = arm(folder / "transfer-seed", seed_specs, manifest, True, tool="read_skill", diagnostic=True)
    seed_file = "harness/skills/" + opt["skill"] + "/SKILL.md"
    original = subprocess.check_output(["git", "show", seed_rev + ":" + seed_file])
    if original != (ROOT / "skill-seeds" / opt["skill"] / "SKILL.md").read_bytes():
        raise ValueError("wrong seed")
    seed = dict(head=seed_rev, digest=sha256(original).hexdigest(), rows=seed_rows, tool=seed_decision["skill"])
    raw = (folder / "tree/harness/skills" / opt["skill"] / "SKILL.md").read_bytes()
    return dict(base=r["base"], head=head, engine=manifest["Engine"], policy=manifest["Policy"],
                thinking=opt["thinking"], skill=opt["skill"], digest=sha256(raw).hexdigest(),
                outcome=r["outcome"], seed=seed, reasons=train["reasons"], recurrence=recurrence,
                stress=stress_report(binary, folder, manifest, seed_rev, head),
                audit=r.get("audit"), audit_usage=audit, mentors=mentors, **reports,
                tokens=r["total"]["tokens"], units=r["total"]["units"])


def report(data):
    raw = (SKILLS / data["skill"] / "SKILL.md").read_bytes()
    if sha256(raw).hexdigest() != data["digest"]:
        raise ValueError("different procedure")
    if set(data["training"]["arms"]["control"]) & set(data["transfer"]["arms"]["control"]):
        raise ValueError("training and transfer overlap")
    usage = []
    for name in ("training", "transfer"):
        if data[name]["tool"]["name"] != data["skill"]:
            raise ValueError("different skill target")
        usage.extend(s["usage"] for s in report_pairs(data[name]))
    mentors = list(data["mentors"].values())
    usage.extend(mentors)
    usage.extend(data["audit_usage"].values())
    if sum(map(tokens, usage)) != data["tokens"] or not math.isclose(sum(map(cost, usage)), data["units"]):
        raise ValueError("ledger mismatch")
    seed = data["seed"]
    original = (ROOT / "skill-seeds" / data["skill"] / "SKILL.md").read_bytes()
    if (sha256(original).hexdigest() != seed["digest"]
            or original.split(b"\n---\n")[0] != raw.split(b"\n---\n")[0]):
        raise ValueError("inconsistent seed metadata")
    probe = data["transfer"]
    _, baseline = report_pairs(dict(split="transfer seed", tool=seed["tool"], k=probe["k"],
                                    arms=dict(control=probe["arms"]["control"], candidate=seed["rows"])))
    compare("seed to evolved", baseline, total(sum(probe["arms"]["candidate"].values(), [])))
    print("training decision", data["outcome"], data["reasons"], "audit", data["audit"])
    print("mentor tokens", sum(map(tokens, mentors)), "round", data["tokens"], "weighted", data["units"])
    usage.append(baseline["usage"])
    stress = data["stress"]
    if set(stress["arms"]["control"]) & (set(probe["arms"]["control"]) | set(data["training"]["arms"]["control"])):
        raise ValueError("stress tasks overlap")
    for side in ("candidate", "seed"):
        if stress["evidence"][side]["name"] != data["skill"]:
            raise ValueError("stress skill mismatch")
        a, b = report_pairs(dict(split="stress " + side, tool=stress["evidence"][side], k=stress["k"],
                                 arms=dict(control=stress["arms"]["control"], candidate=stress["arms"][side])))
        if side == "candidate":
            usage.append(a["usage"])
        usage.append(b["usage"])
    compare("seed to evolved", *(total(sum(stress["arms"][s].values(), [])) for s in ("seed", "candidate")))
    print("including supplemental diagnostics", sum(map(tokens, usage)), "weighted", round(sum(map(cost, usage)), 1))
    return sum(map(tokens, usage)), round(sum(map(cost, usage)), 1)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    parser.add_argument("--run", type=Path, default=RUNS / "r06")
    parser.add_argument("--binary", default=str(ROOT.parent / "bin/rsi"))
    args = parser.parse_args()
    saved = read(SAVED)
    if args.verify_runs and verify(args.binary, args.run) != saved:
        raise ValueError("snapshot mismatch")
    report(saved)
