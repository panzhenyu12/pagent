"""Shared trace and paired-cost checks for read-only review experiments."""
from collections import Counter
from hashlib import sha256
import json
import math

from compare_rg import load_run
from compare_review import ROOT, WEIGHTS, cost, grade, tokens


TOOLS = ["rg_search", "read_file", "read_artifact"]


def read(path):
    return json.loads(path.read_text())


def digest(text):
    return sha256(text.encode()).hexdigest()


def verify_specs(plan):
    specs = {}
    for split, keys in plan["splits"].items():
        if sorted(keys) != sorted(p.stem for p in (ROOT / split).glob("*.json")):
            raise ValueError("changed split")
        for key in keys:
            s = read(ROOT / split / (key + ".json"))
            # Match the Go TaskSpec field order for these answer-only probes.
            canonical = {k: s[k] for k in ("id", "prompt", "fixture_dir", "fixture_hash", "diagnostic",
                                            "read_only", "timeout_sec", "grader")}
            fp = digest(json.dumps(canonical, ensure_ascii=False, separators=(",", ":")))
            if (s != canonical or not s["diagnostic"] or not s["read_only"] or s["id"] != key
                    or key in specs or fp != plan["tasks"].get(key)):
                raise ValueError("changed task")
            files = sha256()
            for f in sorted((ROOT / split / s["fixture_dir"]).iterdir()):
                raw = f.read_bytes()
                files.update(f"F {f.name} {len(raw)}\n".encode() + raw + b"\n")
            if files.hexdigest() != s["fixture_hash"]:
                raise ValueError("changed input data")
            specs[key] = s
    if specs.keys() != plan["tasks"].keys():
        raise ValueError("wrong tasks")
    return specs


def verify_trial(t, events, spec, plan, arm, tools):
    task = spec["id"]
    if (not t["diagnostic"] or t["task_fingerprint"] != plan["tasks"][task]
            or t["fixture_hash"] != spec["fixture_hash"] or t["eval_limits"] != plan["limits"]
            or t["harness_commit"] != plan["engine"] or t["harness_fingerprint"] != arm["Fingerprint"]
            or t["policy_provider"] + ":" + t["policy_model"] != plan["policy"]
            or t["thinking"] != plan["thinking"] or t.get("temperature") is not None):
        raise ValueError("wrong trial settings")
    billed = Counter()
    steps = 0
    users, turns = [], []
    for event in events:
        if (event.get("harness_fingerprint") != arm["Fingerprint"] or event.get("hook_failure")
                or event.get("origin") == "hook"):
            raise ValueError("unexpected harness or hook")
        if event.get("origin") == "user":
            users.append(event["message"]["content"])
        if step := event.get("step"):
            steps += 1
            if (step["system_sha256"] != arm["SystemSHA256"] or step["tools_sha256"] != tools
                    or step["tools"] != TOOLS or step.get("web_search") or step.get("temperature") is not None
                    or step["provider"] + ":" + step["model"] != plan["policy"]
                    or step["thinking"] != plan["thinking"]
                    or step["max_tokens"] != int(plan["limits"].split("/")[-1])
                    or not math.isclose(cost(step["usage"]), step["weighted_units"])):
                raise ValueError("unexpected exposure or step settings")
            billed.update(step["usage"])
        if turn := event.get("turn"):
            if (turn.get("error") or turn["steps"] != t["steps"]
                    or bool(turn.get("truncated")) != bool(t.get("truncated"))
                    or bool(turn.get("stopped_by_guard")) != bool(t.get("stopped_by_guard"))):
                raise ValueError("unexpected turn status")
            turns.append(turn.get("answer", ""))
    passed = grade(spec, t.get("answer", ""))
    if (turns != [t.get("answer", "")] or users != [spec["prompt"]] or steps != t["steps"] or not steps
            or t["grade"]["passed"] != passed or t["grade"]["score"] != int(passed)
            or billed != Counter(t["usage"]) or not math.isclose(cost(billed), t["weighted_units"])):
        raise ValueError("grade or cost mismatch")
    return [int(passed), steps, *(billed[k] for k in WEIGHTS), int(bool(t.get("truncated"))),
            int(bool(t.get("stopped_by_guard"))), billed["reasoning"]]


def trace(folder, key):
    return [json.loads(line) for line in (folder / "traces" / (key + "_t0.jsonl")).read_text().splitlines()]


def batch(folder, specs):
    """Accept a supplement only for local replay errors preceding a live request."""
    repair = folder.with_name(folder.name + "-prefix")
    extra = load_run(repair) if repair.exists() else {}
    count = len(extra)
    rows = {}
    for line in (folder / "trials.jsonl").read_text().splitlines():
        t = json.loads(line)
        key = t["task_id"]
        if key not in specs or key in rows or t["trial_idx"] != 0:
            raise ValueError("unexpected task or repetition")
        events = trace(folder, key)
        if t["validity"] != "ok":
            if (t["validity"] != "agent_error" or not t["error"].endswith(": draft prefix diverged")
                    or any(e.get("origin") == "hook" for e in events)):
                raise ValueError("failed live run")
            t, events = extra.pop((key, 0)), trace(repair, key)
        rows[key] = (t, events)
    if extra or rows.keys() != specs.keys():
        raise ValueError("unmatched repair or missing task")
    return rows, count


def prefix(events):
    return [(e["message"] if "message" in e else {k: v for k, v in e["step"].items() if k != "duration_ms"})
            for e in events if "message" in e or "step" in e]


def check_review(events, base, note):
    hooks = [i for i, e in enumerate(events) if e.get("origin") == "hook"]
    if len(hooks) != 1:
        raise ValueError("expected one review")
    pos = hooks[0]
    hook = events[pos]
    if (hook.get("hook_failure") or hook.get("origin_subtype") != "before_complete"
            or hook.get("message") != {"role": "user", "content": note}
            or "step" in hook or "turn" in hook or prefix(events[:pos]) != base
            or not any(e.get("step") for e in events[pos+1:])):
        raise ValueError("different evidence, draft, or review")
    return events[:pos] + events[pos+1:]


def usage(row):
    # Reasoning is included in output. It is retained separately for audit only.
    return Counter(dict(zip([*WEIGHTS, "reasoning"], row[2:])))


def totals(pairs, name):
    u = Counter()
    for p in pairs:
        u.update(usage(p[name]))
    return dict(usage=u, tokens=tokens(u), units=round(cost(u), 4))


def compare(pairs, before, after):
    a, b = totals(pairs, before), totals(pairs, after)
    results = [(p[before][0], p[after][0]) for p in pairs]
    return dict(pairs=len(results), passed_before=sum(x for x, _ in results),
                passed_after=sum(y for _, y in results), fixed=results.count((0, 1)), hurt=results.count((1, 0)),
                tokens_before=a["tokens"], tokens_after=b["tokens"], units_before=a["units"], units_after=b["units"])


def probe_draft(events, spec, probe):
    [pos] = [i for i, e in enumerate(events) if e.get("origin") == "hook"]
    initial = events[:pos]
    msgs = [e["message"] for e in initial if e.get("message")]
    steps = [e["step"] for e in initial if e.get("step")]
    calls = msgs[1]["tool_calls"]
    results = msgs[2]["tool_results"]
    if (len(msgs) != 4 or len(steps) != 2 or any(tokens(s["usage"]) for s in steps)
            or [[c["name"], c["arguments"]] for c in calls] != probe["calls"]
            or msgs[3] != {"role": "assistant", "content": probe["draft"]}
            or [r["call_id"] for r in results] != [c["id"] for c in calls]
            or any(r.get("is_error") for r in results)):
        raise ValueError("changed or billed synthetic prefix")
    return initial, [int(grade(spec, probe["draft"])), 2, 0, 0, 0, 0, 0]


def check_pair(actual, pairs, before, after):
    expected = compare(pairs, before, after)
    if set(expected) != set(actual) or any(not math.isclose(actual[k], v, abs_tol=1e-5)
                                           for k, v in expected.items()):
        raise ValueError("paired accounting mismatch")
