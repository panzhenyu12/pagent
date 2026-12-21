"""Recompute the L2 calculator comparison without publishing calls or answers."""
import argparse
from collections import Counter
import math
from pathlib import Path

from replay_pairs import arm, history, report_pairs, total
from compare_review import ROOT, WEIGHTS, cost, tokens
from replay_m3b_followup import RUNS, SIDES, SNAPSHOT, read

SAVED = SNAPSHOT.with_name("r05.json")


def verify(binary, folder):
    manifest, opt, r, decision = history(binary, folder)
    if r["options"] != opt or r["base"] != manifest["Base"] or r.get("audit"):
        raise ValueError("expected the original training-only measurement")
    specs = {s["id"]: s for s in map(read, (ROOT / opt["split"]).glob("*.json"))}
    arms = {s: arm(folder / s, specs, manifest, s == "candidate") for s in SIDES}
    mentors = {p.stem: read(p)["usage"] for p in [folder / "analysis.json", *sorted(folder.glob("proposal-*.json")),
                                                *sorted(folder.glob("critic-*.json"))]}
    for s, rows in arms.items():
        if Counter(total(sum(rows.values(), []))["usage"]) != Counter({k: r["charges"][s]["usage"][k] for k in WEIGHTS}):
            raise ValueError("incorrect policy bill")
    if mentors != {k: v["usage"] for k, v in r["charges"].items() if k not in SIDES}:
        raise ValueError("incorrect mentor bill")
    return dict(base=r["base"], head=r["changes"]["head"], engine=manifest["Engine"], policy=manifest["Policy"],
                split=opt["split"], thinking=opt["thinking"], k=opt["k"], reasons=decision["reasons"],
                tool=decision["tool"], arms=arms, mentors=mentors, tokens=r["total"]["tokens"], units=r["total"]["units"])


def report(data):
    both = report_pairs(data)
    mentor = list(data["mentors"].values())
    all_usage = [s["usage"] for s in both] + mentor
    if (sum(map(tokens, all_usage)) != data["tokens"]
            or not math.isclose(sum(map(cost, all_usage)), data["units"])):
        raise ValueError("ledger mismatch")
    print("decision", data["reasons"], "mentor tokens", sum(map(tokens, mentor)),
          "total", data["tokens"], "weighted", data["units"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    parser.add_argument("--run", type=Path, default=RUNS / "r05")
    parser.add_argument("--binary", default=str(ROOT.parent / "bin/rsi"))
    args = parser.parse_args()
    saved = read(SAVED)
    if args.verify_runs and verify(args.binary, args.run) != saved:
        raise ValueError("snapshot mismatch")
    report(saved)
