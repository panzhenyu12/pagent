"""Paired scoring for RSI 03. Compare the exact draft with its own reviewed answer."""
import argparse
from collections import Counter
import json
import math
from pathlib import Path
import re

from compare_rg import load_run

ROOT = Path(__file__).resolve().parent
WEIGHTS = {"uncached_input": 1, "cache_read": .2, "cache_write": 1.25, "output": 4}


def cost(usage):
    return sum(usage[k] * w for k, w in WEIGHTS.items())


def tokens(usage):
    return sum(usage[k] for k in WEIGHTS)


def split_trace(events, prompt):
    """Mirror RunTurn's continuation/reset rules; a user hook is not a new task."""
    usage = Counter()
    draft, before = None, None
    answer, steps, users, turns, extra_tools = "", 0, 0, 0, 0
    for e in events:
        if e.get("hook_failure") or e["type"] in {"reset", "snapshot", "compaction", "usage"}:
            raise ValueError("unexpected side effect or legacy trace")
        if step := e.get("step"):
            steps += 1
            if (step["step"], step["provider"], step["model"], step.get("thinking"),
                    step.get("max_tokens"), step.get("temperature"), step["phase"], step["tools"]) != (
                    steps, "openai_responses", "deepseek-flash", "high", 8192, None, "loop",
                    ["rg_search", "read_file", "read_artifact"]):
                raise ValueError("inconsistent model, step, or tool settings")
            if not math.isclose(cost(step["usage"]), step["weighted_units"]):
                raise ValueError("step cost mismatch")
            usage.update(step["usage"])
        if msg := e.get("message"):
            if msg["role"] == "assistant":
                if calls := msg.get("tool_calls"):
                    answer = ""
                    if draft is not None:
                        extra_tools += len(calls)
                else:
                    answer += msg.get("content", "")
            elif msg["role"] == "user":
                kind = e.get("origin"), e.get("origin_subtype")
                if kind == ("user", None) and msg["content"] == prompt:
                    users += 1
                elif kind == ("hook", "before_complete") and draft is None and answer.strip():
                    draft, before, answer = answer, usage.copy(), ""
                elif kind != ("synthetic", "continuation"):
                    raise ValueError("unexpected prompt or repeated review")
        if turn := e.get("turn"):
            turns += 1
            if turn.get("answer", "") != answer or turn["steps"] != steps or turn.get("error"):
                raise ValueError("turn result does not match assistant messages")
    if users != 1 or turns != 1 or not steps or not answer.strip():
        raise ValueError("expected one complete evaluation turn")
    return draft, before, answer, usage, steps, extra_tools


def grade(spec, text):
    grader = spec["grader"]
    if set(grader) != {"kind", "answer_regex"} or grader["kind"] != "regex" or not grader["answer_regex"]:
        raise ValueError("expected a frozen answer-only grader")
    return all(re.search(expr, text, re.ASCII) is not None for expr in grader["answer_regex"])


def inspect(folder, t, spec, control=None):
    if (t["fixture_hash"], t["harness_fingerprint"], t.get("temperature"), t["policy_provider"],
            t["policy_model"]) != (spec["fixture_hash"], "4f890ad7", None, "openai_responses", "deepseek-flash"):
        raise ValueError("trial settings differ from the RSI 02 control")
    path = folder / "traces" / Path(t["trace_path"]).name
    if control is not None:
        path = folder / ("t%d" % t["trial_idx"]) / "traces" / path.name
    with path.open() as f:
        draft, before, answer, usage, steps, extra = split_trace(map(json.loads, f), spec["prompt"])
    reviewed = draft is not None
    if not reviewed:
        draft, before = answer, usage
    start, end = grade(spec, draft), grade(spec, answer)
    if (steps != t["steps"] or usage != Counter(t["usage"]) or not math.isclose(cost(usage), t["weighted_units"])
            or answer != t["answer"] or end != t["grade"]["passed"] or int(end) != t["grade"]["score"]):
        raise ValueError("trace, grade or usage mismatch")
    if control is not None and (control["answer"] != draft or before != Counter(control["usage"])
                                or start != control["grade"]["passed"] or control["fixture_hash"] != t["fixture_hash"]):
        raise ValueError("replay does not reproduce the control")
    return Counter(n=1, reviewed=int(reviewed), changed=int(draft != answer), extra_tools=extra,
                   draft=int(start), final=int(end), fixed=int(end and not start), hurt=int(start and not end),
                   tokens0=tokens(before), tokens1=tokens(usage), units0=cost(before), units1=cost(usage),
                   **{"extra_" + k: usage[k] - before[k] for k in WEIGHTS})


def compare(folder, split, k, replay_of=None, scores=None):
    trials = load_run(folder)
    controls = load_run(replay_of) if replay_of else None
    specs = {p.stem: json.loads(p.read_text()) for p in (ROOT / split).glob("*.json")}
    keys = {(task, i) for task in specs for i in range(k)}
    if not keys or set(trials) != keys or (controls is not None and set(controls) != keys):
        raise ValueError("missing or unexpected trials")
    by_task, rows = {}, []
    for key in sorted(keys):
        name, i = key
        metrics = inspect(folder, trials[key], specs[name], controls[key] if controls is not None else None)
        by_task.setdefault(name, Counter()).update(metrics)
        rows.append({"task_id": name, "trial_idx": i, "validity": "ok",
                     "grade": {"score": metrics["draft"], "passed": bool(metrics["draft"])}})
    if scores:
        with scores.open("x") as f:
            for row in rows:
                print(json.dumps(row), file=f)
    total = Counter()
    for group in by_task.values():
        total.update(group)
    for cost_key in ("tokens", "units"):
        a, b = total[cost_key+"0"], total[cost_key+"1"]
        total[cost_key+"_pct"] = round(100*(b/a-1), 2)
    return {"tasks": by_task, "total": total}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("folder", type=Path)
    parser.add_argument("--split", choices=["focused-v2", "trace-cases", "focused", "temporal"], required=True)
    parser.add_argument("--k", type=int, default=3)
    parser.add_argument("--replay-of", type=Path)
    parser.add_argument("--scores", type=Path, help="new draft-only JSONL for rsi calibrate")
    print(json.dumps(compare(**vars(parser.parse_args())), indent=2))
