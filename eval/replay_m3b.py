"""Replay the first autonomous selection offline. Holdout data stays aggregated."""
import argparse
from collections import Counter
import json
import math
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory

from compare_review import ROOT, WEIGHTS, cost, tokens
from compare_rg import load_run

SNAPSHOT = ROOT / "experiments/m3b-first/round.json"
RUN = ROOT.parent / "runs/m3b-first/r01"
ARMS = ("control", "candidate")


def extract():
    result = json.loads((RUN / "result.json").read_text())
    training, heldout, usage = {}, {}, {}
    for side in ARMS:
        for audit in [False, True]:
            name = ("audit-" if audit else "") + side
            split = "heldout" if audit else "focused-v2"
            tasks = {p.stem: json.loads(p.read_text()) for p in (ROOT / split).glob("*.json")}
            folder = RUN / name
            rows = load_run(folder)
            if rows.keys() != {(key, i) for key in tasks for i in range(3)}:
                raise ValueError("incomplete evaluation")
            total = Counter()
            passed = 0
            for (key, i), row in sorted(rows.items()):
                spec = tasks[key]
                billed = Counter()
                trace = folder / "traces" / f"{key}_t{i}.jsonl"
                for line in trace.read_text().splitlines():
                    step = json.loads(line).get("step")
                    if step:
                        if (step["model"], step["thinking"], step["max_tokens"]) != ("deepseek-flash", "high", 8192):
                            raise ValueError("wrong policy")
                        billed.update(step["usage"])
                # Go omits empty answers. A truncated empty result still counts.
                ok = all(re.search(pattern, row.get("answer", "")) for pattern in spec["grader"]["answer_regex"])
                if (row["grade"]["score"] != int(ok) or row.get("diagnostic", False) != audit
                        or billed != Counter(row["usage"]) or not math.isclose(cost(billed), row["weighted_units"])):
                    raise ValueError("trace, role, grade or cost mismatch")
                passed += int(ok)
                total.update(billed)
                if not audit:
                    training.setdefault(key, []).append([i, int(ok), *(billed[k] for k in WEIGHTS)])
            if audit:
                heldout[side] = [passed, len(rows)]
            usage[name] = total
    for stage in ("analysis", "proposal-0", "critic-0", "proposal-1", "critic-1"):
        call = json.loads((RUN / f"{stage}.json").read_text())
        usage[stage] = call["usage"]
    if any(Counter(result["charges"][s]["usage"]) != u for s, u in usage.items()):
        raise ValueError("stage ledger mismatch")
    if sum(tokens(u) for u in usage.values()) != result["total"]["tokens"] or not math.isclose(
            sum(cost(u) for u in usage.values()), result["total"]["units"]):
        raise ValueError("round ledger mismatch")
    for side, field in zip(ARMS, ("before", "after")):
        passed, n = heldout[side]
        if passed / n != result["audit"][field]:
            raise ValueError("holdout mismatch")
    return {"training": training, "audit": heldout, "usage": usage}


def replay(binary, evidence):
    with TemporaryDirectory() as tmp:
        cmd = [binary, "readjudicate"]
        for j, side in enumerate(ARMS):
            file = Path(tmp) / side
            summed = Counter()
            with file.open("w") as sink:
                for task, rows in evidence["training"].items():
                    if [r[0] for r in rows] != [0, 1, 2] * 2:
                        raise ValueError("unpaired trials")
                    for idx, passed, *counts in rows[j * 3:j * 3 + 3]:
                        u = dict(zip(WEIGHTS, counts, strict=True))
                        summed.update(u)
                        row = dict(schema_version=1, task_id=task, trial_idx=idx,
                                   policy_provider="openai_responses", policy_model="deepseek-flash",
                                   thinking="high", harness_fingerprint=("4f890ad7", "a633de73")[j],
                                   validity="ok", grade=dict(score=passed, passed=bool(passed)),
                                   usage=u, weighted_units=cost(u))
                        print(json.dumps(row), file=sink)
            if any(summed[k] != evidence["usage"][side][k] for k in WEIGHTS):
                raise ValueError("bad subtotal")
            cmd += ["-incumbent" if j == 0 else "-candidate", file]
        decision = json.loads(subprocess.check_output(cmd))["decision"]
    c = decision["comparison"]
    if not decision["accepted"] or decision["reasons"] != ["cost_reduction"] or c["valid_pairs"] != 18:
        raise ValueError("unexpected decision")
    print(f"focused-v2 {c['incumbent_score']:.2%} -> {c['candidate_score']:.2%}, "
          f"delta threshold {decision['calibration']['delta']:.2%}, weighted change {c['delta_c']:+.2%}")
    print("heldout", evidence["audit"])
    for name, u in evidence["usage"].items():
        print(f"{name:16} {tokens(u):>7} tokens  {cost(u):>9.1f} units")
    print("total", sum(tokens(u) for u in evidence["usage"].values()), "tokens")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    evidence = json.loads(SNAPSHOT.read_text())
    if args.verify_runs and extract() != evidence:
        raise ValueError("snapshot differs from local evidence")
    replay(args.binary, evidence)
