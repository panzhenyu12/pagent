"""Replay the M3 prompt decisions without exporting answers, paths or audit examples."""
import argparse
from collections import Counter
import json
import math
import re
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

from compare_rg import load_run
from compare_review import ROOT, WEIGHTS, cost, grade, tokens
from replay_m3b_followup import adjudicate, read

RUNS = ROOT.parent / "runs"
SAVED = ROOT / "experiments/m3-close/stability.json"
SIDES = ("control", "candidate")


def arm(folder):
    rows = {}
    protocol = None
    for (key, idx), row in sorted(load_run(folder).items()):
        spec = read(ROOT / "focused-v2" / (key + ".json"))
        events = list(map(json.loads, (folder / "traces" / f"{key}_t{idx}.jsonl").read_text().splitlines()))
        usage = Counter()
        for event in events:
            if step := event.get("step"):
                usage.update(step["usage"])
                if (step["provider"], step["model"], step["thinking"]) != (
                        row["policy_provider"], row["policy_model"], row["thinking"]):
                    raise ValueError("different model settings")
        answers = [e["turn"].get("answer", "") for e in events if e.get("turn")]
        passed = grade(spec, row.get("answer", ""))
        params = {k: row[k] for k in ("policy_provider", "policy_model", "thinking", "eval_limits", "harness_fingerprint")}
        if (row["fixture_hash"] != spec["fixture_hash"] or answers != [row.get("answer", "")]
                or row["grade"]["score"] != int(passed) or usage != Counter(row["usage"])
                or not math.isclose(cost(usage), row["weighted_units"])
                or protocol is not None and params != protocol or idx != len(rows.get(key, []))):
            raise ValueError("trial mismatch")
        protocol = params
        rows.setdefault(key, []).append([int(passed), *(usage[k] for k in WEIGHTS), usage["reasoning"]])
    return dict(protocol=protocol, rows=rows)


def collect(binary):
    proof = json.loads(subprocess.check_output([binary, "confirm", "-name", "m3-final", "-verify-only"]))
    data = dict(stable=proof["stable"], blocks=[])
    folders = [RUNS/"confirm/m3-final"/name for name in ("b01", "b02")] + [RUNS/"m3-renew/r01"]
    for folder in folders:
        r = read(folder/"result.json")
        decision = adjudicate(binary, folder/"control", folder/"candidate", r["base"], r["changes"]["head"])
        if decision != r["decision"]:
            raise ValueError("training decision mismatch")
        data["blocks"].append(dict(changes=r["changes"], outcome=r["outcome"], audit=r.get("audit"),
                                   charges=r["charges"], total=r["total"], reasons=decision["reasons"],
                                   arms={side: arm(folder/side) for side in SIDES}))
    return data


def check_cost(receipt, usage):
    if (Counter(receipt["usage"]) != usage or tokens(usage) != receipt["tokens"]
            or not math.isclose(cost(usage), receipt["units"])):
        raise ValueError("usage mismatch")


def replay(binary, block):
    tasks = {f.stem: read(f) for f in (ROOT/"focused-v2").glob("*.json")}
    with TemporaryDirectory() as tmp:
        args = [binary, "readjudicate"]
        for side, flag in zip(SIDES, ("-incumbent", "-candidate")):
            a = block["arms"][side]
            if a["rows"].keys() != tasks.keys() or any(len(v) != 3 for v in a["rows"].values()):
                raise ValueError("missing trial")
            usage = Counter()
            path = Path(tmp)/side
            with path.open("w") as f:
                for key, triples in a["rows"].items():
                    for idx, (passed, *values) in enumerate(triples):
                        u = dict(zip((*WEIGHTS, "reasoning"), values, strict=True))
                        usage.update(u)
                        print(json.dumps(dict(schema_version=1, task_id=key, trial_idx=idx, validity="ok",
                                              fixture_hash=tasks[key]["fixture_hash"], **a["protocol"],
                                              grade=dict(score=passed, passed=bool(passed)), usage=u,
                                              weighted_units=cost(u))), file=f)
            check_cost(block["charges"][side], usage)
            args += [flag, path]
        decision = json.loads(subprocess.check_output(args))["decision"]
    c = decision["comparison"]
    total = Counter()
    for charge in block["charges"].values():
        check_cost(charge, Counter(charge["usage"]))
        total.update(charge["usage"])
    check_cost(block["total"], total)
    # This snapshot records three training rejections. It has no audit traces.
    if (c["valid_pairs"] != 18 or decision["reasons"] != block["reasons"]
            or decision["accepted"] or block["audit"] is not None or block["outcome"] != "rejected"):
        raise ValueError("selection mismatch")
    return decision


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--export", type=Path)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    data = collect(args.binary) if args.export else read(SAVED)
    first, second, new = data["blocks"]
    if first["changes"] != second["changes"] or first["changes"] == new["changes"]:
        raise ValueError("incorrect candidate pairing")
    for name, block in zip(("AB", "BA", "new"), data["blocks"]):
        d = replay(args.binary, block)
        c = d["comparison"]
        print(name, round(c["incumbent_score"]*18), "->", round(c["candidate_score"]*18),
              "of 18, gain", c["total_gain"], "hurt", c["total_hurt"],
              "tokens", d["tokens_before"], d["tokens_after"], "weighted", f"{c['delta_c']:+.2%}", d["reasons"])
    if data["stable"] is not False:
        raise ValueError("stability mismatch")
    if args.verify_runs and data != collect(args.binary):
        raise ValueError("raw records differ")
    if args.export:
        text = json.dumps(data, ensure_ascii=False, indent=2)
        text = re.sub(r"\[\s*\d+(?:,\s*\d+)+\s*\]", lambda m: json.dumps(json.loads(m[0])), text)
        args.export.write_text(text + "\n")


if __name__ == "__main__":
    main()
