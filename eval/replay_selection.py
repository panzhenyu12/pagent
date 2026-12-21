"""Replay ten historical comparisons. Only synthetic IDs, scores and usage leave runs/."""
import argparse
from collections import Counter
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

from compare_rg import load_run, measure, source_lines
from compare_review import ROOT, cost, grade, inspect, split_trace

SNAPSHOT = ROOT / "experiments/m3a/pairs.json"
RUNS = ROOT.parent / "runs"


def pack(passed, usage):
    return [int(passed), *(usage[k] for k in ("uncached_input", "cache_read", "cache_write", "output"))]


def specs(split):
    return {p.stem: json.loads(p.read_text()) for p in sorted((ROOT / split).glob("*.json"))}


def batch(folder, split):
    rows = load_run(folder)
    if rows.keys() != {(task, i) for task in specs(split) for i in range(3)}:
        raise ValueError(f"incomplete batch in {folder}")
    return rows


def focused(name):
    folder = RUNS / "m1b" / ("focused-" + name)
    data = specs("focused")
    result = {}
    for key, trial in batch(folder, "focused").items():
        spec = data[key[0]]
        stats = measure(folder, trial, source_lines(spec), spec["prompt"])
        fp = "4f890ad7" if name.startswith("reconcile") else "124766a6"
        if (trial["fixture_hash"] != spec["fixture_hash"] or trial["harness_fingerprint"] != fp
                or trial["policy_model"] != "deepseek-flash" or trial["policy_provider"] != "openai_responses"
                or trial.get("temperature") is not None or grade(spec, trial["answer"]) != bool(stats["passed"])
                or abs(cost(trial["usage"]) - stats["units"]) > 1e-6):
            raise ValueError(f"control mismatch {key}")
        result[key] = pack(stats["passed"], trial["usage"])
    return result


def extract():
    cases = {}
    for version in ("v1", "v2"):
        old, new = focused("v1"), focused("rg-" + version)
        cases["01-" + version] = [(task, i, old[task, i], new[task, i]) for task, i in sorted(old)]
    cases["02"] = []
    for offset, suffix in [(0, ""), (3, "-repeat")]:
        old, new = focused("rg-v2" + suffix), focused("reconcile-v1" + suffix)
        cases["02"] += [(task, i + offset, old[task, i], new[task, i]) for task, i in sorted(old)]
    for arm in ("broad", "selective"):
        for suite in (["focused-v2", "trace-cases", "replay"] + (["temporal"] if arm == "selective" else [])):
            replay = suite == "replay"
            split = "trace-cases" if replay else suite
            folder = RUNS / "rsi03" / arm / split
            if replay:
                folder = RUNS / "rsi03" / ("replay" if arm == "broad" else "selective-replay")
            controls = batch(RUNS / "m1b/trace-cases", split) if replay else {}
            data = specs(split)
            pairs = cases[f"03-{arm}-{suite}"] = []
            for key, t in sorted(batch(folder, split).items()):
                spec = data[key[0]]
                metrics = inspect(folder, t, spec, controls.get(key))
                usage = Counter(t["usage"])
                with (ROOT.parent / t["trace_path"]).open() as f:
                    _, before, _, _, _, _ = split_trace(map(json.loads, f), spec["prompt"])
                pairs.append((*key, pack(metrics["draft"], before or usage), pack(metrics["final"], usage)))
    return {name: [list(row) for row in rows] for name, rows in cases.items()}


def snapshot(cases):
    return "{\n" + ",\n".join(
        f'  "{name}": [\n    ' + ",\n    ".join(json.dumps(r) for r in rows) + "\n  ]"
        for name, rows in cases.items()) + "\n}\n"


def run(binary, cases):
    for name, rows in cases.items():
        split = next((k for k in ("focused-v2", "trace-cases", "temporal") if name.endswith(k)), "focused")
        if name.endswith("replay"):
            split = "trace-cases"
        data = specs(split)
        diagnostic = name.endswith(("replay", "temporal"))
        with TemporaryDirectory() as tmp:
            args = [binary, "readjudicate"]
            if diagnostic:
                args.append("-diagnostic")
            for j, side in enumerate(["incumbent", "candidate"]):
                file = Path(tmp) / side
                with file.open("w") as f:
                    for task, i, a, b in rows:
                        ok, uncached, cached, write, out = (a, b)[j]
                        u = dict(uncached_input=uncached, cache_read=cached, cache_write=write, output=out)
                        fp = "124766a6" if name.startswith("01") or name == "02" and j == 0 else "4f890ad7"
                        print(json.dumps(dict(schema_version=1, task_id=task, trial_idx=i, fixture_hash=data[task]["fixture_hash"],
                                              policy_provider="openai_responses", policy_model="deepseek-flash", thinking="high",
                                              harness_fingerprint=fp, validity="ok", grade=dict(score=ok, passed=bool(ok)),
                                              usage=u, weighted_units=cost(u))), file=f)
                args += ["-" + side, file]
            result = json.loads(subprocess.check_output(args))["decision"]
        cmp = result["comparison"]
        n = cmp["valid_pairs"]
        raw = result["tokens_after"] / result["tokens_before"] - 1
        print(f"{name:28} {round(cmp['incumbent_score']*n):2} -> {round(cmp['candidate_score']*n):2}/{n}"
              f"  δ {result['calibration']['delta']:.2%}  tokens {raw:+.2%}  units {cmp['delta_c']:+.2%}  "
              f"{'accept' if result['accepted'] else 'reject'} {','.join(result['reasons'])}")
        if n != len(rows) or result["diagnostic"] != diagnostic or result["accepted"] != (name == "02"):
            raise ValueError(f"unexpected selection for {name}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    if args.verify_runs and snapshot(extract()) != SNAPSHOT.read_text():
        raise ValueError("saved score pairs differ from local evidence")
    run(args.binary, json.loads(SNAPSHOT.read_text()))
