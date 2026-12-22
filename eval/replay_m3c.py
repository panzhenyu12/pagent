"""Verify the paired M3c measurements. Only --verify-runs needs local traces."""
import argparse
import json
from pathlib import Path
import re
import subprocess

from replay_m3b_r09 import ROOT, collect, pairs_for, verify
from review_audit import compare, read

DIR = ROOT / "experiments/m3c"
SAVED = DIR / "results.json"
RUN = ROOT.parent / "runs/m3c"
SIGNALS = {"test_failed", "build_failed", "superseded_row", "row_mismatch"}
CONTRACT = SIGNALS | {"sequence_type", "line_count", "missing_key"}
PLANS = {"rows": ("rules.json", "probes.json", "dev-conflict", ""),
         "contract": ("contract.json", "confirm.json", "dev-contract", "v2-")}


def replay(inputs, gate):
    cmd = ["go", "run", "./eval/experiments/m3b-first/r09/replay", "-gate", gate]
    return json.loads(subprocess.check_output(cmd, cwd=ROOT.parent, input=json.dumps(inputs), text=True))


def snapshot():
    data = {}
    for gate, (_, probes, _, prefix) in PLANS.items():
        def route(inputs, mode):
            if mode == "rows" and name == "natural":
                data["posthoc"] = replay(inputs, "contract")
            return replay(inputs, mode)
        for name in ("controlled", "natural"):
            data[prefix+name] = collect(RUN/(prefix+name), name == "controlled", gate,
                                        probes_file=DIR/probes, replay=route)
    return data


def audit(data):
    seen = set()
    for gate, (rules, probes, split, prefix) in PLANS.items():
        signals = SIGNALS if gate == "rows" else CONTRACT
        natural = data[prefix+"natural"]["plan"]
        if seen.intersection(natural["tasks"]):
            raise ValueError("reused source tasks")
        seen.update(natural["tasks"])
        for name in ("natural", "controlled"):
            d = data[prefix+name]
            verify(d, name == "controlled", arms=read(DIR/rules), probes_file=DIR/probes,
                   split=split, signals=signals)
            if any(d["plan"][k] != natural[k] for k in ("engine", "policy", "thinking", "limits", "system",
                                                        "fingerprint", "tasks", "splits", "concurrency", "limit")):
                raise ValueError("changed evaluation conditions")
            if d["current"] != [r["reasons"] for r in d["result"]["on_demand"]["decisions"]]:
                raise ValueError("changed route")
    if len(data["posthoc"]) != len(data["natural"]["current"]) or any(
            set(r or []) - CONTRACT for r in data["posthoc"]):
        raise ValueError("invalid retrospective decisions")


def report(data):
    for name, d in data.items():
        if name == "posthoc":
            continue
        for split, keys in {"all": None, **d["plan"]["splits"]}.items():
            p = pairs_for(d, keys, fixed="conflict", signals=CONTRACT)
            for arm in ("draft", *(r["name"] for r in d["plan"]["rules"]), "frozen"):
                m = compare(p, "draft", arm)
                print(name, split, "routed" if arm == "frozen" else arm,
                      f'pass={m["passed_after"]}/{len(p)} fixed={m["fixed"]}/{len(p)-m["passed_before"]} '
                      f'hurt={m["hurt"]} tokens={m["tokens_after"]} units={m["units_after"]}')
        active = [r for r in d["result"]["on_demand"]["decisions"] if r["reasons"]]
        print(name, "triggered", len(active), "missed fixes", d["result"]["on_demand"]["skipped_vs_fixed"]["fixed"],
              "paid", d["result"]["total"]["tokens"])
    p = pairs_for(data["natural"], fixed="conflict", signals=CONTRACT)
    for row, reasons in zip(p, data["posthoc"]):
        row["posthoc"] = row["conflict"] if reasons else row["draft"]
    print("Post-hoc on initial drafts with the initial rule only", compare(p, "draft", "posthoc"))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    parser.add_argument("--export", type=Path)
    args = parser.parse_args()
    data = snapshot() if args.export else read(SAVED)
    audit(data)
    if args.verify_runs and snapshot() != data:
        raise ValueError("local traces differ from snapshot")
    if args.export:
        text = json.dumps(data, ensure_ascii=False, indent=2)
        compact = re.sub(r"\[\s*\d+(?:,\s*\d+)+\s*\]", lambda m: json.dumps(json.loads(m[0])), text)
        if json.loads(compact) != data:
            raise ValueError("snapshot changed")
        with args.export.open("x") as out:
            out.write(compact+"\n")
    report(data)


if __name__ == "__main__":
    main()
