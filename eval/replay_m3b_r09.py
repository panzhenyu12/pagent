"""Audit frozen demand routing, the corrected gate and synthetic probes separately."""
import argparse
from collections import Counter
from hashlib import sha256
import json
import math
import subprocess

from compare_review import ROOT, cost, grade, tokens
from replay_m3b_followup import RUNS, SNAPSHOT, read
from replay_m3b_r07 import digest, verify_specs, verify_trial
from replay_m3b_r08 import batch, check_review, compare, prefix, totals

RUN = RUNS / "stability/r09"
SAVED = SNAPSHOT.with_name("r09.json")
RULES = read(SAVED.with_suffix("") / "rules.json")
PROBES = SAVED.with_suffix("") / "probes.json"
ROUTE = next(r for r in RULES if r.get("on_demand"))
FIXED = ROUTE["name"]


def draft_input(events, draft):
    # Exclude metadata, grader, identifiers, and everything after the boundary.
    messages = [{k: v for k, v in e["message"].items() if k in ("role", "tool_calls", "tool_results")}
                for e in events if e.get("message")]
    return dict(prompt=events_prompt(events), draft=draft, messages=messages)


def events_prompt(events):
    [prompt] = [e["message"]["content"] for e in events if e.get("origin") == "user"]
    return prompt


def reroute(inputs, executable=None):
    command = [executable] if executable else ["go", "run", "./eval/experiments/m3b-first/r09/replay"]
    run = subprocess.run(command, cwd=ROOT.parent, text=True, input=json.dumps(inputs),
                         stdout=subprocess.PIPE, check=True)
    replay = json.loads(run.stdout)
    if replay["rule"] != ROUTE["rule"] or len(replay["decisions"]) != len(inputs):
        raise ValueError("changed CLI rule or decision count")
    return replay["decisions"]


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


def collect(folder, controlled=False, executable=None):
    plan, result = read(folder / "manifest.json"), read(folder / "result.json")
    if digest((ROOT.parent / "harness/system_prompt.md").read_text().rstrip("\r\n")) != plan["system"]:
        raise ValueError("system drift")
    specs = verify_specs(plan)
    probes = read(PROBES)
    rules = plan["rules"]
    rows = {key: [] for key in specs}
    exposure = dict(Fingerprint=plan["fingerprint"], SystemSHA256=plan["system"])
    inputs, retries = [], 0
    for b in range(plan["k"]):
        drafts = {}
        for pos in range(int(controlled), len(rules) + 1):
            trials, count = batch(folder / f"b{b+1:02}-p{pos:02}", specs)
            retries += count
            for i, key in enumerate(sorted(specs)):
                t, events = trials[key]
                if pos == 0:
                    rows[key].append({})
                    drafts[key] = prefix(events)
                    inputs.append(draft_input(events, t["answer"]))
                    name = "draft"
                else:
                    if controlled:
                        initial, values = probe_draft(events, specs[key], probes[key])
                        drafts[key] = prefix(initial)
                        inputs.append(draft_input(initial, probes[key]["draft"]))
                        rows[key].append(dict(draft=values))
                    rule = rules[(i+b+pos-1) % len(rules)]
                    name = rule["name"]
                    events = check_review(events, drafts[key], (plan["generic"] + " " + rule["rule"]).strip())
                values = verify_trial(t, events, specs[key], plan, exposure, result["tools"])
                if values[6:8] != [0, 0]:
                    raise ValueError("incomplete answer")
                rows[key][-1][name] = values[:6] + values[8:]
    return dict(plan=plan, result=result, rows=rows, retries=retries, current=reroute(inputs, executable))


def check_pair(actual, pairs, before, after):
    expected = compare(pairs, before, after)
    if set(expected) != set(actual) or any(not math.isclose(actual[k], v, abs_tol=1e-5)
                                           for k, v in expected.items()):
        raise ValueError("paired accounting mismatch")


def pairs_for(data, keys=None):
    rows = data["rows"]
    result = data["result"]["on_demand"]
    pairs = []
    for b in range(data["plan"]["k"]):
        for i, key in enumerate(sorted(rows)):
            j = b * len(rows) + i
            decision = result["decisions"][j]
            if (decision["task_id"], decision["block"]) != (key, b+1):
                raise ValueError("different task or repetition")
            p = dict(rows[key][b])
            for name, reasons in (("frozen", decision["reasons"]), ("current", data["current"][j])):
                if reasons is not None and (not reasons or set(reasons) - {
                        "unread_range", "missing_source", "unverified_claim"}):
                    raise ValueError("unknown decision")
                p[name] = p[FIXED] if reasons else p["draft"]
                p[name + "_reasons"] = reasons
            if keys is None or key in keys:
                pairs.append(p)
    return pairs


def verify(data, controlled=False):
    plan, result, rows = data["plan"], data["result"], data["rows"]
    rules = [ROUTE] if controlled else RULES
    specs = verify_specs(plan)
    if (plan["k"] != (1 if controlled else 3) or plan["rules"] != rules
            or set(plan["splits"]) != {"dev-route", "dev-route-transfer"}
            or specs.keys() != rows.keys() or bool(result.get("scripted")) != controlled
            or result.get("omission") or len(result["tools"]) != 64
            or plan.get("probes") != (sha256(PROBES.read_bytes()).hexdigest() if controlled else None)):
        raise ValueError("changed plan")
    names = [r["name"] for r in rules]
    for blocks in rows.values():
        if len(blocks) != plan["k"]:
            raise ValueError("missing repetition")
        for p in blocks:
            if set(p) != {"draft", *names}:
                raise ValueError("bad arms")
            for name, v in p.items():
                if (len(v) != 7 or any(type(x) is not int or x < 0 for x in v)
                        or v[0] > 1 or v[1] < 1 or v[6] > v[5]
                        or (name != "draft" and (v[1] <= p["draft"][1] or
                            any(a < b for a, b in zip(v[2:], p["draft"][2:])) or v[5] == p["draft"][5]))):
                    raise ValueError("invalid trial")
    if controlled:
        for key, probe in read(PROBES).items():
            if rows[key][0]["draft"] != [int(grade(specs[key], probe["draft"])), 2, 0, 0, 0, 0, 0]:
                raise ValueError("invalid controlled initial grade")
    route = result["on_demand"]
    if (route["rule"] != FIXED or len(route["decisions"]) != len(data["current"])
            or len(data["current"]) != plan["k"] * len(rows)):
        raise ValueError("invalid decisions")
    pairs = pairs_for(data)
    draft = totals(pairs, "draft")
    paid = draft["usage"].copy()
    for name in names:
        paid.update(totals(pairs, name)["usage"])
        paid.subtract(draft["usage"])
        check_pair(result["from_draft"][name], pairs, "draft", name)
        if name != names[0]:
            check_pair(result["from_generic"][name], pairs, names[0], name)
    # Go omits the optional reasoning field on a zero-usage prefix.
    if not draft["usage"]["reasoning"]:
        draft["usage"].pop("reasoning", None)
    if not paid["reasoning"]:
        paid.pop("reasoning", None)
    if (draft != result["draft"] or dict(usage=paid, tokens=tokens(paid), units=round(cost(paid), 4)) != result["total"]
            or (controlled and (draft["tokens"] or data["current"] != [d["reasons"] for d in route["decisions"]]))):
        raise ValueError("billed prefix or changed probe route")
    check_pair(route["from_draft"], pairs, "draft", "frozen")
    check_pair(route["from_fixed"], pairs, FIXED, "frozen")
    check_pair(route["triggered"], [p for p in pairs if p["frozen_reasons"]], "draft", FIXED)
    check_pair(route["skipped_vs_fixed"], [p for p in pairs if not p["frozen_reasons"]], "draft", FIXED)


def report(data):
    for split, keys in {**data["plan"]["splits"], "all": data["rows"]}.items():
        pairs = pairs_for(data, keys)
        for name in ("draft", *(r["name"] for r in data["plan"]["rules"]), "frozen", "current"):
            s = compare(pairs, "draft", name)
            correct = s["passed_after"]
            errors = len(pairs)-s["passed_before"]
            u = s["units_after"]
            per = f"{u/correct:.2f}" if correct and u else "n/a"
            print(f"{split:19} {name:9} {correct:2}/{len(pairs)} fixes={s['fixed']}/{errors} "
                  f"hurt={s['hurt']} tokens={s['tokens_after']} weighted={u:.2f} per_pass={per}")
            if name in ("frozen", "current"):
                active = [p for p in pairs if p[name+"_reasons"]]
                missed = [p for p in pairs if not p[name+"_reasons"] and not p["draft"][0]]
                reasons = Counter(r for p in active for r in p[name+"_reasons"])
                print("  reviewed", len(active), "correct drafts", sum(p["draft"][0] for p in active),
                      "missed errors", len(missed), "missed fixes", sum(p[FIXED][0] for p in missed), dict(reasons))
    print("Paid", data["result"]["total"])


def historical_replay(executable=None):
    """Known regression only. Reuse R8 proof outcomes, not the new evidence prompt."""
    from replay_m3b_r08 import RUN as previous, trace
    old = read(SAVED.with_name("r08.json"))["natural"]
    inputs = []
    for block in range(old["plan"]["k"]):
        for key in sorted(old["rows"]):
            events = trace(previous / f"b{block+1:02}-p00", key)
            [draft] = [e["turn"]["answer"] for e in events if e.get("turn")]
            inputs.append(draft_input(events, draft))
    return reroute(inputs, executable)


def historical_result(decisions):
    old = read(SAVED.with_name("r08.json"))["natural"]
    pairs = [dict(old["rows"][key][b]) for b in range(old["plan"]["k"]) for key in sorted(old["rows"])]
    if len(pairs) != len(decisions) or RULES[1] not in old["plan"]["rules"]:
        raise ValueError("changed prior comparison")
    for p, d in zip(pairs, decisions):
        p["routed"] = p["proof"] if d else p["draft"]
    return compare(pairs, "draft", "routed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    args = parser.parse_args()
    snapshot = read(SAVED)
    historical = snapshot["historical"]
    if (historical_result(historical["decisions"]) != historical["comparison"]
            or args.verify_runs and historical_replay() != historical["decisions"]):
        raise ValueError("historical regression mismatch")
    print("Known R8 regression with prior proof rule", historical["comparison"])
    for key, folder in (("natural", RUN), ("probes", RUN.with_name("r09-probes"))):
        data = snapshot[key]
        verify(data, key == "probes")
        if args.verify_runs and collect(folder, key == "probes") != data:
            raise ValueError("private trace mismatch")
        print(key)
        report(data)


if __name__ == "__main__":
    main()
