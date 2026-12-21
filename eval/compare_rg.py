"""Compare two local runs of the frozen focused suite without printing trace text."""
import argparse
from collections import Counter
import json
from pathlib import Path
import re

FOCUSED = Path(__file__).resolve().parent / "focused"


def load_run(folder):
    trials = {}
    for line in (folder / "trials.jsonl").read_text().splitlines():
        trial = json.loads(line)
        key = trial["task_id"], trial["trial_idx"]
        if key in trials or trial["validity"] != "ok":
            raise ValueError(f"{folder} has a duplicate or failed execution {key}")
        trials[key] = trial
    return trials


def source_lines(spec):
    # Each (source line number, verbatim text) pair is unique within a focused
    # task, even when rg omits the path or read_artifact omits the file header.
    lines = set()
    for path in (FOCUSED / spec["fixture_dir"]).iterdir():
        if path.is_file():
            for row in enumerate(path.read_text().splitlines(), 1):
                if row in lines:
                    raise ValueError(f"Ambiguous source line in {path}")
                lines.add(row)
    if not lines:
        raise ValueError("Empty fixture")
    return lines


def measure(folder, trial, expected, prompt):
    trace = folder / "traces" / Path(trial["trace_path"]).name
    visible, calls = set(), []
    steps, billed, first_user = 0, Counter(), None
    warned = followed = False
    folded = folded_121 = 0
    for line in trace.read_text().splitlines():
        event = json.loads(line)
        if step := event.get("step"):
            if (step["provider"], step["model"], step["thinking"], step["max_tokens"]) != (
                trial["policy_provider"], trial["policy_model"], "high", 8192
            ):
                raise ValueError(f"Different policy or settings in {trace}")
            if step["phase"] == "loop" and step.get("tools") != ["rg_search", "read_file", "read_artifact"]:
                raise ValueError(f"Different tool set in {trace}")
            billed.update(step["usage"])
            steps += 1
        message = event.get("message", {})
        if first_user is None and message.get("role") == "user":
            first_user = message.get("content")
        for call in message.get("tool_calls", []):
            calls.append(call["name"])
            if warned and call["name"] in ("read_file", "rg_search"):
                followed = True
        for result in message.get("tool_results", []):
            content = result["content"]
            tool = result["tool_name"]
            if tool == "rg_search" and "[rg_search truncated:" in content:
                warned = True
            if tool == "read_file" and content.startswith("[output truncated:"):
                folded += 1
                folded_121 += int(content.startswith("[output truncated: total 121 lines,"))
            # Only visible rows count. A linked artifact or a range header
            # alone does not imply the omitted middle was read.
            for row in content.splitlines():
                if tool == "read_artifact":
                    row = re.sub(r"^\d+: ", "", row)
                match = re.fullmatch(r"(?:[\w./-]+:)?(\d+): ?(.*)", row)
                if match:
                    visible.add((int(match[1]), match[2]))
    if not steps or steps != trial["steps"]:
        raise ValueError(f"Incomplete step trace in {trace}")
    if first_user != prompt or billed != Counter(trial["usage"]):
        raise ValueError(f"Task prompt or token ledger mismatch in {trace}")
    passed = trial["grade"]["passed"]
    usage = trial["usage"]
    tokens = sum(usage[k] for k in ("uncached_input", "cache_read", "cache_write", "output"))
    return Counter(trials=1, passed=int(passed), full=int(expected <= visible),
                   rows=len(expected & visible), expected=len(expected), warned=int(warned),
                   followed=int(followed), single_rg_failure=int(not passed and calls == ["rg_search"]),
                   folded=folded, folded_121=folded_121, artifacts=calls.count("read_artifact"),
                   tokens=tokens, units=trial["weighted_units"], **usage)


def compare(before, after):
    a, b = load_run(before), load_run(after)
    specs = {p.stem: json.loads(p.read_text()) for p in FOCUSED.glob("*.json")}
    if a.keys() != b.keys() or set(a) != {(task, i) for task in specs for i in range(3)}:
        raise ValueError("Expected the same three trials per focused task")
    totals = [Counter(), Counter()]
    for task, spec in sorted(specs.items()):
        expected = source_lines(spec)
        group = [Counter(), Counter()]
        for i in range(3):
            pair = a[task, i], b[task, i]
            for field in ("harness_fingerprint", "policy_provider", "policy_model", "fixture_hash"):
                if pair[0][field] != pair[1][field]:
                    raise ValueError(f"{task} trial {i} differs in {field}")
            if pair[0]["fixture_hash"] != spec["fixture_hash"]:
                raise ValueError(f"{task} fixture differs from the frozen suite")
            for j, folder in enumerate((before, after)):
                group[j].update(measure(folder, pair[j], expected, spec["prompt"]))
        print(task, *[f"passed {g['passed']}/3, full {g['full']}/3, "
                      f"rows {g['rows']}/{g['expected']}, mean units {g['units']/3:.1f}" for g in group], sep=" | ")
        for total, g in zip(totals, group):
            total.update(g)
    for folder, total in zip((before, after), totals):
        total["units"] = round(total["units"], 2)
        print(folder, json.dumps(dict(total), sort_keys=True))
    for metric in ("tokens", "units"):
        x, y = (t[metric] / t["trials"] for t in totals)
        print(f"mean {metric} {x:.1f} -> {y:.1f} ({(y/x-1):+.2%})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path)
    parser.add_argument("after", type=Path)
    args = parser.parse_args()
    compare(args.before, args.after)
