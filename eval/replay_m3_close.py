"""Audit the independent filtered review. Raw replay never calls the model."""
import argparse
import json
from pathlib import Path
import re

from replay_m3c import CONTRACT, ROOT, SAVED as PRIOR, collect, compare, pairs_for, read, replay, verify
from replay_m3b_r09 import draft_input
from review_audit import trace

DIR = ROOT/"experiments/m3-close"
RUN = ROOT.parent/"runs/m3-close"
SIGNALS = CONTRACT | {"duplicate_key", "excluded_row"}
SAVED = DIR/"filtered.json"


def snapshot():
    data = {}
    for name in ("natural", "controlled"):
        data[name] = collect(RUN/name, name == "controlled", "filtered",
                             probes_file=DIR/"probes.json", replay=replay)
    # Retrospective only. Same historical continuation, different route.
    old = read(PRIOR)["v2-natural"]
    inputs = []
    for b in range(old["plan"]["k"]):
        for key in sorted(old["rows"]):
            events = trace(RUN.parent/"m3c"/"v2-natural"/f"b{b+1:02}-p00", key)
            [answer] = [e["turn"]["answer"] for e in events if e.get("turn")]
            inputs.append(draft_input(events, answer))
    data["retro"] = replay(inputs, "filtered")
    return data


def audit(data):
    natural = data["natural"]["plan"]
    history = read(PRIOR)
    for prior in ("natural", "v2-natural"):
        if set(natural["tasks"]) & set(history[prior]["rows"]):
            raise ValueError("reused development case")
    for name in ("natural", "controlled"):
        d = data[name]
        verify(d, name == "controlled", arms=read(DIR/"rules.json"), probes_file=DIR/"probes.json",
               split="dev-filter", signals=SIGNALS)
        if any(d["plan"][key] != natural[key] for key in ("engine", "policy", "thinking", "limits",
               "system", "fingerprint", "tasks", "splits", "concurrency", "limit")):
            raise ValueError("incompatible controls")
        if d["current"] != [r["reasons"] for r in d["result"]["on_demand"]["decisions"]]:
            raise ValueError("different routing")
    old = pairs_for(history["v2-natural"], fixed="conflict", signals=CONTRACT)
    if len(old) != len(data["retro"]) or any(set(r or []) - SIGNALS for r in data["retro"]):
        raise ValueError("invalid replay")
    for p, reasons in zip(old, data["retro"]):
        p["retro"] = p["conflict"] if reasons else p["draft"]
    return compare(old, "draft", "retro")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--export", type=Path)
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    data = snapshot() if args.export else read(SAVED)
    print("Earlier inputs only", audit(data))
    if args.verify_runs and snapshot() != data:
        raise ValueError("raw trace mismatch")
    if args.export:
        text = json.dumps(data, ensure_ascii=False, indent=2)
        text = re.sub(r"\[\s*\d+(?:,\s*\d+)+\s*\]", lambda m: json.dumps(json.loads(m[0])), text)
        if json.loads(text) != data:
            raise ValueError("snapshot changed")
        with args.export.open("x") as f:
            f.write(text+"\n")
    for name in ("natural", "controlled"):
        d = data[name]
        for split, keys in {"all": None, **d["plan"]["splits"]}.items():
            rows = pairs_for(d, keys, fixed="conflict", signals=SIGNALS)
            for arm in ("draft", *(r["name"] for r in d["plan"]["rules"]), "frozen"):
                m = compare(rows, "draft", arm)
                print(name, split, "routed" if arm == "frozen" else arm,
                      f'passed={m["passed_after"]}/{len(rows)} corrected={m["fixed"]}/{len(rows)-m["passed_before"]} '
                      f'hurt={m["hurt"]} tokens={m["tokens_after"]} weighted={m["units_after"]}')
        route = d["result"]["on_demand"]
        print("Triggered", route["triggered"]["pairs"], "missed fixes", route["skipped_vs_fixed"]["fixed"],
              "paid", d["result"]["total"]["tokens"])


if __name__ == "__main__":
    main()
