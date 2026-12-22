"""Validate redacted outcome-check totals. Only --verify-runs needs the local traces."""
import argparse
from collections import Counter
import json
from pathlib import Path
import subprocess

from compare_review import ROOT
from replay_confirm import check_cost
from review_audit import read

SAVED = ROOT / "experiments/m3-final-check/results.json"
ARMS = ("draft", "located", "after", "filled", "reserved")


def collect(binary):
    manifest = read(ROOT.parent/"runs/confirm-review/final-check/manifest.json")
    if not manifest["located_only"]:
        raise ValueError("expected a single shared located intervention")
    fields = ("thinking", "k", "max_steps", "max_repeat", "max_tokens", "task_budget", "limit", "concurrency")
    result = dict(engine=manifest["Engine"], model=manifest["Model"], provider=manifest["Provider"],
                  suites=manifest["Suites"], config={k: manifest["Options"][k] for k in fields})
    for name, extra in (("line-proof", ["-training-only"]), ("final-check", [])):
        result[name] = json.loads(subprocess.check_output(
            [binary, "check-final", "-name", name, *extra], cwd=ROOT.parent))
    return result


def check_stage(stage, n, general):
    if set(stage) != {*ARMS, "gain_vs_located", "hurt_vs_located", "skipped_reviews"}:
        raise ValueError("unexpected stage fields")
    draft, base, after, filled, reserved = (stage[k] for k in ARMS)
    for key in ARMS:
        a = stage[key]
        check_cost(a["cost"], Counter(a["cost"]["usage"]))
        if (a["pairs"] != n or not 0 <= a["passed"] <= n or not 0 <= a["guard_stops"] <= n
                or not 0 <= a["changes"] <= a["verified"] <= n or a["model_steps"] < n
                or not 0 <= a["refills"] <= a["reads"] <= 3*a["refills"] <= 3*n
                or not a["reads"] <= a["requested_lines"] <= min(120*a["refills"], 64*a["reads"])
                or key in ("draft", "located", "after") and a["reads"]):
            raise ValueError("inconsistent stage or gap budget")
        if general != ("content" not in a):
            raise ValueError("content grading outside the declared tasks")
        if not general:
            c = a["content"]
            if (min(c.values()) < 0 or c["errors"] != draft["content"]["errors"]
                    or c["unparsed"] != draft["content"]["unparsed"] or c["repaired"] > c["errors"]
                    or c["errors"]+c["unparsed"]+c["regressions"] > n or c["errors"]+draft["passed"] > n):
                raise ValueError("invalid membership denominator")
    for a in (after, filled):
        if (any(a[k] != base[k] for k in ("cost", "model_steps", "guard_stops"))
                or abs(a["passed"] - base["passed"]) > a["changes"]):
            raise ValueError("local verification cannot add model calls")
    if abs(filled["passed"] - after["passed"]) > filled["refills"]:
        raise ValueError("change without a page read")
    skipped = stage["skipped_reviews"]
    gain, hurt = stage["gain_vs_located"], stage["hurt_vs_located"]
    if (min(gain, hurt, skipped) < 0 or gain+hurt > n or reserved["passed"] != base["passed"] + gain-hurt
            or not skipped and reserved != filled or not 0 <= base["guard_stops"]-reserved["guard_stops"] <= skipped
            or not draft["model_steps"] <= reserved["model_steps"] <= base["model_steps"]-skipped
            or not draft["cost"]["tokens"] <= reserved["cost"]["tokens"] <= base["cost"]["tokens"]):
        raise ValueError("unmatched early exit or contrast")


def validate(data):
    k = data["config"]["k"]
    for name in ("line-proof", "final-check"):
        study = data[name]
        previous = name == "line-proof"
        suites = ("train",) if previous else ("train", "scope", "general")
        expected = {f"b{i:02}-{s}" for i in (1, 2) for s in suites}
        if set(study["stages"]) != expected or study["training_only"] != previous:
            raise ValueError("wrong suite membership")
        used = Counter()
        for label, stage in study["stages"].items():
            split = label.split("-")[1]
            check_stage(stage, 24 if previous else (8 if split == "train" else 5)*k, split == "general")
            used.update(stage["located"]["cost"]["usage"])
        if not previous:
            check_cost(study["collected"], used)


def report(data):
    for name in ("line-proof", "final-check"):
        for label, stage in sorted(data[name]["stages"].items()):
            print(name, label)
            for key in ARMS:
                a = stage[key]
                c = a.get("content", {})
                print(f"  {key:<8} {a['passed']}/{a['pairs']} fixes={c.get('repaired','-')}/{c.get('errors','-')} "
                      f"steps={a['model_steps']} stops={a['guard_stops']} tokens={a['cost']['tokens']} "
                      f"units={a['cost']['units']:.1f} reads={a['reads']} lines={a['requested_lines']}")
    print("fresh model tokens", data["final-check"]["collected"]["tokens"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--export", type=Path)
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    data = collect(args.binary) if args.export else read(SAVED)
    validate(data)
    if args.verify_runs and collect(args.binary) != data:
        raise ValueError("local run differs from snapshot")
    if args.export:
        args.export.write_text(json.dumps(data, ensure_ascii=False, indent=2)+"\n")
    report(data)
