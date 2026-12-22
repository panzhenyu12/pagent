"""Audit development repairs. Only --verify-runs needs model traces and a Go toolchain."""
import argparse
from collections import Counter
from hashlib import sha256
import json
from pathlib import Path
import re
import subprocess

from compare_review import ROOT
from replay_confirm import check_cost
from review_audit import read

DIR = ROOT/"experiments/m3-dev"
SAVED = DIR/"results.json"
RUNS = ROOT.parent/"runs/dev-check"
TRIALS = {"targeted": "repair", "generic": "repair-generic", "compact": "repair-short"}


def prefix(path):
    # Test log durations and working paths can vary. Compare instructions,
    # ordered operations, the tool outcomes and the pre-intervention claim.
    result = []
    for line in path.read_text().splitlines():
        e = json.loads(line)
        if e.get("origin_subtype") == "before_complete":
            return result
        if (step := e.get("step")) and any(step["usage"].values()):
            raise ValueError("a scripted prefix used model tokens")
        if m := e.get("message"):
            result.append((m["role"], m.get("content"), m.get("tool_calls")))
            for r in m.get("tool_results", []):
                value = r["content"].splitlines()[0] if r["tool_name"] == "exec" else r["content"]
                result.append((r["tool_name"], r.get("is_error", False), value))
    raise ValueError("missing intervention")


def audit_dependencies(folder, k, controlled_only):
    # Supplemental check only. The Go regrader has already validated each
    # source as one arithmetic function without comments, strings or imports.
    tasks = {c["prompt"]: c for c in read(DIR/"cases.json") if c["group"] == "dependency"}
    total = linked = 0
    for path in folder.glob("*.jsonl"):
        task = None
        writes = {}
        accepted = {}
        for line in path.read_text().splitlines():
            event = json.loads(line)
            m = event.get("message") or {}
            if event.get("origin") == "user":
                task = tasks.get(m["content"])
                if not task:
                    break
            for call in m.get("tool_calls", []):
                if call["name"] == "write_file":
                    writes[call["id"]] = call["arguments"]
            for r in m.get("tool_results", []):
                if r["tool_name"] == "write_file" and not r.get("is_error"):
                    w = writes[r["call_id"]]
                    accepted[w["path"]] = w["content"]
        if task:
            first, second = task["functions"]
            src = accepted.get(second.lower()+".go", task["initial"][1])
            total += 1
            linked += bool(re.search(r"\b"+re.escape(first)+r"\s*\(", src))
    if total != k*(1 if controlled_only else 4):
        raise ValueError("wrong dependency sample count")
    return linked, total


def collect(binary, regrade):
    result = {"arms": {}, "engines": {}}
    prefixes = None
    for arm, name in TRIALS.items():
        folder = RUNS/name
        plan = read(folder/"manifest.json")
        if plan.get("generic", False) != (arm == "generic") or plan.get("compact", False) != (arm == "compact"):
            raise ValueError("unexpected development arm")
        result["engines"][arm] = plan["Engine"]
        params = {s: plan[s] for s in ("Model", "Provider", "System", "Suite", "Fingerprint")}
        params.update({s: plan["Options"][s] for s in ("thinking", "k", "max_steps", "max_repeat", "max_tokens",
                                                       "task_budget", "limit", "concurrency")})
        if params != result.setdefault("config", params):
            raise ValueError("protocol drift")
        starts = {p.name: prefix(p) for p in folder.glob("controlled-*.jsonl")}
        if len(starts) != 4*params["k"] or prefixes is not None and starts != prefixes:
            raise ValueError("changed scripted starting states")
        prefixes = starts
        report = read(folder/"result.json")
        if regrade:
            proof = json.loads(subprocess.check_output([binary, "dev-check", "-name", name, "-verify-only"],
                                                       cwd=ROOT.parent, text=True))
            if report != proof:
                raise ValueError("local regrade differs")
            linked, total = audit_dependencies(folder, params["k"], arm != "targeted")
            print(f"{folder.name} final callers referencing their provider {linked}/{total}")
        result["arms"][arm] = report
    return result


def check_group(s, n):
    errors, repaired, hurt = s["ContentErrors"], s["Repaired"], s["Regressions"]
    if (s["Pairs"] != n or not 0 <= repaired <= errors <= n or not 0 <= hurt <= n-errors
            or not 0 <= s["Before"] <= n-errors <= s["CodeBefore"] <= n
            or not 0 <= s["After"] <= n-errors+repaired-hurt <= s["CodeAfter"] <= n
            or not 0 <= s["Triggered"] <= n or not 0 <= s["StepsBefore"] <= s["StepsAfter"]
            or not 0 <= s["FalseBefore"] <= errors or not 0 <= s["FalseAfter"] <= errors-repaired+hurt
            or not s["Triggered"] and (s["Base"] != s["Final"] or s["Before"] != s["After"] or repaired or hurt)):
        raise ValueError("invalid paired results")
    for side in ("Base", "Final"):
        check_cost(s[side], Counter(s[side]["usage"]))


def validate(data):
    cfg = data["config"]
    if cfg["Suite"] != sha256((DIR/"cases.json").read_bytes()).hexdigest() or data["arms"].keys() != TRIALS.keys():
        raise ValueError("changed suite or comparison")
    k = cfg["k"]
    for name, trial in data["arms"].items():
        bill = Counter()
        for key, size in (("Natural", 8), ("Transfer", 4), ("Controlled", 4)):
            s = trial[key]
            n = size*k if key == "Controlled" or name == "targeted" else 0
            check_group(s, n)
            if key == "Controlled" and (s["Base"]["tokens"] or s["ContentErrors"] != n or s["FalseBefore"] != n):
                raise ValueError("wrong controlled baseline")
            bill.update(s["Final"]["usage"])
        check_cost(trial["Total"], bill)
        if trial["Total"]["units"] > cfg["limit"]:
            raise ValueError("budget overrun")
        if name == "targeted":
            groups = trial["Groups"]
            if set(groups) != {"omission", "dependency", "false-pass", "retest"}:
                raise ValueError("missing family")
            for s in groups.values():
                check_group(s, 2*k)
            for key, value in trial["Natural"].items():
                if isinstance(value, int) and sum(g[key] for g in groups.values()) != value:
                    raise ValueError("family totals differ")


def report(data):
    arms = data["arms"]
    for label, s in [("natural", arms["targeted"]["Natural"]), ("transfer", arms["targeted"]["Transfer"]),
                     *((k, v["Controlled"]) for k, v in arms.items())]:
        print(f"{label} n={s['Pairs']} pass={s['Before']}->{s['After']} content fixes={s['Repaired']}/{s['ContentErrors']} "
              f"unsupported PASS={s['FalseBefore']}->{s['FalseAfter']} steps={s['StepsAfter']} "
              f"tokens={s['Final']['tokens']} units={s['Final']['units']:.1f}")
    print("paid tokens", sum(a["Total"]["tokens"] for a in arms.values()))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--export", type=Path)
    parser.add_argument("--binary", default="./bin/rsi")
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    data = collect(args.binary, False) if args.export else read(SAVED)
    validate(data)
    if args.verify_runs and collect(args.binary, True) != data:
        raise ValueError("local receipts differ from saved snapshot")
    if args.export:
        args.export.write_text(json.dumps(data, ensure_ascii=False, indent=2)+"\n")
    report(data)
