"""Shared verification for trials with optional tool or skill reads."""
from collections import Counter
import json
import math
from tempfile import TemporaryDirectory

from compare_rg import load_run
from compare_review import WEIGHTS, cost, grade, tokens
from replay_m3b_followup import SIDES, adjudicate, compare, read


def arm(folder, specs, manifest, candidate, *, tool="xt_aggregate", diagnostic=False):
    trials = load_run(folder)
    options = manifest["Options"]
    if trials.keys() != {(key, i) for key in specs for i in range(options["k"])}:
        raise ValueError("incomplete trials")
    rows = {}
    for (task, i), t in sorted(trials.items()):
        events = [json.loads(line) for line in
                  (folder / "traces" / f"{task}_t{i}.jsonl").read_text().splitlines()]
        steps = [e["step"] for e in events if "step" in e]
        billed = Counter()
        for step in steps:
            if (step["provider"] + ":" + step["model"] != manifest["Policy"]
                    or step["thinking"] != options["thinking"] or step["max_tokens"] != options["max_tokens"]
                    or (tool in step.get("tools", [])) != candidate):
                raise ValueError("unexpected protocol or exposure")
            billed.update(step["usage"])
        results = [r for e in events for r in e.get("message", {}).get("tool_results", [])
                   if r["tool_name"] == tool]
        passed = grade(specs[task], t.get("answer", ""))
        if ([e["turn"].get("answer", "") for e in events if "turn" in e] != [t.get("answer", "")]
                or len(steps) != t["steps"] or billed != Counter(t["usage"])
                or t["grade"]["score"] != int(passed) or bool(t.get("diagnostic")) != diagnostic
                or specs[task]["fixture_hash"] != t["fixture_hash"]
                or not math.isclose(cost(billed), t["weighted_units"])):
            raise ValueError("inconsistent grade, fixture, answer or billing")
        errors = sum(bool(r.get("is_error")) or r["content"].startswith("[output truncated:") for r in results)
        rows.setdefault(task, []).append([int(passed), len(results), errors, *(billed[k] for k in WEIGHTS)])
    return rows


def total(rows):
    usage = {k: sum(r[i + 3] for r in rows) for i, k in enumerate(WEIGHTS)}
    return dict(n=len(rows), passed=sum(r[0] for r in rows), usage=usage)


def history(binary, folder):
    # The Go reader verifies the exact tool code, call IDs and recalculated
    # results, then replays selection in order (including prior novelty).
    manifest = read(folder / "manifest.json")
    opt = manifest["Options"]
    with TemporaryDirectory() as tmp:
        for n in range(1, opt["round"] + 1):
            d = folder.parent / f"r{n:02d}"
            r = read(d / "result.json")
            decision = adjudicate(binary, d / "control", d / "candidate", r["base"], r["changes"]["head"],
                                  ["-history", tmp + "/ledger", "-record", d.name, "-split", r["options"]["split"]])
            if decision != r["decision"]:
                raise ValueError(f"decision drift in {d.name}")
    return manifest, opt, r, decision


def report_pairs(data):
    a, b = (data["arms"][s] for s in SIDES)
    if a.keys() != b.keys() or any(len(rows) != data["k"] for rows in [*a.values(), *b.values()]):
        raise ValueError("incomplete snapshot")
    pairs = [(x, y) for k in a for x, y in zip(a[k], b[k])]
    tool = data["tool"]
    if (tool.get("exposed", tool.get("offered")) != len(pairs) or sum(y[1] for _, y in pairs) != tool["calls"]
            or sum(y[2] for _, y in pairs) != tool["errors"] or any(x[1] for x, _ in pairs)):
        raise ValueError("call count mismatch")
    both = [total(rows) for rows in zip(*pairs)]
    compare(data["split"], *both)
    for task in a:
        compare(task, total(a[task]), total(b[task]))
    for key in ("used", "unused"):
        subset = [(x, y) for x, y in pairs if (y[1] > y[2]) == (key == "used")]
        if len(subset) != tool[key]["pairs"]:
            raise ValueError("activation mismatch")
        if subset:
            sides = [total(rows) for rows in zip(*subset)]
            for side, label in zip(sides, ("before", "after")):
                if (side["passed"] != tool[key]["passed_" + label]
                        or tokens(side["usage"]) != tool[key]["tokens_" + label]
                        or not math.isclose(cost(side["usage"]), tool[key]["units_" + label])):
                    raise ValueError("subset mismatch")
            compare(key, *sides)
    return both
