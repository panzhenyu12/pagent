"""Screen a complete set of paired review combinations. No network or model calls."""
import argparse
from collections import Counter
from hashlib import sha256
import json
from pathlib import Path
import re

from compare_review import ROOT, cost, grade, tokens
from review_audit import (batch, check_pair, check_review, compare, digest, prefix, probe_draft,
                          read, totals, usage, verify_specs, verify_trial)


def expand(rules):
    """Independently render each check and require all subsets, including the control."""
    if not rules or rules[0] != {"name": "generic", "rule": ""}:
        raise ValueError("expected an empty generic control")
    expanded, atoms, masks = [], {}, {}
    for i, r in enumerate(rules):
        name = r["name"]
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", name) or name in masks or name == "draft":
            raise ValueError("ambiguous check name")
        if "combine" in r:
            parts = r["combine"]
            if (set(r) != {"name", "combine"} or len(parts) < 2 or len(set(parts)) != len(parts)
                    or any(p not in atoms for p in parts)):
                raise ValueError("invalid composition")
            text = " ".join(atoms[p] for p in parts)
        else:
            if set(r) != {"name", "rule"}:
                raise ValueError("expected fixed reviews")
            text = r["rule"]
            parts = [name] if i else []
            if i:
                atoms[name] = text
        if (len(text.encode()) > 512 or text != text.strip() or len(text.splitlines()) > 1
                or any(text == p["rule"] for p in expanded)):
            raise ValueError("invalid review text")
        masks[name] = frozenset(parts)
        expanded.append(dict(r, rule=text))
    if not atoms or len(set(masks.values())) != len(masks) or len(masks) != (1 << len(atoms)):
        raise ValueError("missing or duplicate subset")
    return expanded, masks


def collect(folder, rules, probes=None):
    """Rebuild rows from trials. Validate each exact prompt, tool result, grade and bill."""
    plan, result = read(folder / "manifest.json"), read(folder / "result.json")
    controlled = probes is not None
    specs = verify_specs(plan)
    scripts = read(probes) if controlled else {}
    if plan["rules"] != expand(rules)[0] or digest((ROOT.parent / "harness/system_prompt.md").read_text().rstrip("\r\n")) != plan["system"]:
        raise ValueError("changed review instructions or system prompt")
    exposure = dict(Fingerprint=plan["fingerprint"], SystemSHA256=plan["system"])
    rows = {key: [] for key in specs}
    repairs = 0
    for b in range(plan["k"]):
        drafts = {}
        for pos in range(int(controlled), len(rules)+1):
            trials, count = batch(folder / f"b{b+1:02}-p{pos:02}", specs)
            repairs += count
            for i, key in enumerate(sorted(specs)):
                t, events = trials[key]
                if pos == 0:
                    name = "draft"
                    rows[key].append({})
                    drafts[key] = prefix(events)
                else:
                    if controlled:
                        initial, values = probe_draft(events, specs[key], scripts[key])
                        if pos == 1:
                            rows[key].append(dict(draft=values))
                            drafts[key] = prefix(initial)
                    r = plan["rules"][(i+b+pos-1) % len(rules)]
                    name = r["name"]
                    note = (plan["generic"] + " " + r["rule"]).strip()
                    events = check_review(events, drafts[key], note)
                v = verify_trial(t, events, specs[key], plan, exposure, result["tools"])
                if v[6:8] != [0, 0]:
                    raise ValueError(f"incomplete answer in {key}")
                rows[key][-1][name] = v[:6]+v[8:]
    return dict(plan=plan, result=result, rows=rows, preflight_retries=repairs)


def pairs(data, split=None):
    keys = data["plan"]["splits"][split] if split else data["rows"]
    return [p for key in keys for p in data["rows"][key]]


def check_bill(saved, u):
    actual = Counter(saved["usage"])
    if actual != u or tokens(u) != saved["tokens"] or round(cost(u), 4) != saved["units"]:
        raise ValueError("shared draft billing mismatch")


def verify(data, rules, probes=None):
    plan, result, rows = data["plan"], data["result"], data["rows"]
    controlled = probes is not None
    expected, masks = expand(rules)
    specs = verify_specs(plan)
    if (plan["rules"] != expected or rows.keys() != specs.keys() or not specs or not plan["generic"]
            or len(result["tools"]) != 64 or plan["k"] < 1 or result.get("omission") or result.get("on_demand")
            or plan["concurrency"] < 1 or result["total"]["units"] > plan["limit"]
            or bool(result.get("scripted")) != controlled or controlled and plan["k"] != 1
            or plan.get("probes") != (sha256(probes.read_bytes()).hexdigest() if controlled else None)):
        raise ValueError("inconsistent plan or output")
    if controlled:
        scripts = read(probes)
        if scripts.keys() != specs.keys():
            raise ValueError("missing probes")
    for key, blocks in rows.items():
        if len(blocks) != plan["k"]:
            raise ValueError("missing repetition")
        for p in blocks:
            if set(p) != {"draft", *masks}:
                raise ValueError("missing arm")
            for name, v in p.items():
                if (len(v) != 7 or any(type(x) is not int or x < 0 for x in v)
                        or v[0] > 1 or v[1] < 1 or v[6] > v[5]
                        or name != "draft" and (v[1] <= p["draft"][1] or v[5] <= p["draft"][5]
                            or any(x < y for x, y in zip(v[2:], p["draft"][2:])))):
                    raise ValueError("invalid trial")
            if controlled:
                correct = int(grade(specs[key], scripts[key]["draft"]))
                if p["draft"] != [correct, 2, 0, 0, 0, 0, 0]:
                    raise ValueError("changed synthetic draft grade or usage")
            elif not tokens(usage(p["draft"])):
                raise ValueError("unbilled sample")
    measurements = pairs(data)
    baseline = totals(measurements, "draft")["usage"]
    check_bill(result["draft"], baseline)
    paid = baseline.copy()
    for name in masks:
        paid.update(totals(measurements, name)["usage"])
        paid.subtract(baseline)
    check_bill(result["total"], paid)
    for control in ("draft", "generic"):
        saved = result["from_"+control]
        if set(saved) != set(masks)-{control}:
            raise ValueError("missing paired comparison")
        for name, receipt in saved.items():
            check_pair(receipt, measurements, control, name)


def screen(rules, development, transfer, controlled):
    """Return an offline retest pool. Never change a deployed policy or audit ledger."""
    if not all((development, transfer, controlled)):
        raise ValueError("empty split")
    expanded, masks = expand(rules)
    natural = development+transfer
    stats = {name: compare(natural, "draft", name) for name in masks}
    faults = {name: compare(controlled, "draft", name) for name in masks}
    control, reference = stats["generic"], faults["generic"]
    active, decisions = [], {}
    for rule in expanded[1:]:
        name = rule["name"]
        s, c = stats[name], faults[name]
        reasons = []
        for split, group in (("development", development), ("transfer", transfer)):
            delta = compare(group, "generic", name)
            if delta["passed_after"] < delta["passed_before"]:
                reasons.append(split+"_loss")
        if s["hurt"]:
            reasons.append("natural_regression")
        if c["fixed"] < reference["fixed"] or c["hurt"] > reference["hurt"]:
            reasons.append("controlled_regression")
        # A cheaper subset must match or beat *every* paired verdict.
        # Equal totals with complementary wins are not redundancy.
        simpler = [other for other in masks if masks[other] < masks[name]
                   and stats[other]["units_after"] <= s["units_after"]
                   and all(p[other][0] >= p[name][0] for p in natural+controlled)]
        if simpler:
            reasons.append("redundant")
        passed, before = s["passed_after"], control["passed_after"]
        if not passed or not before:
            reasons.append("undefined_cost_per_pass")
        else:
            ratio = s["units_after"] * before / (control["units_after"] * passed)
            if ratio > 1.10 + 1e-10:
                reasons.append("cost_limit")
            if passed <= before and ratio > .95 + 1e-10:
                reasons.append("no_gain")
        decisions[name] = dict(status="retire" if reasons else "retest", reasons=reasons, covered_by=simpler)
        if not reasons:
            # Flatten retained combinations. A retired standalone check must
            # not be reintroduced just to resolve a combination dependency.
            active.append(dict(name=name, rule=rule["rule"]))
    return dict(decisions=decisions, next_rules=[expanded[0], *active] if active else [])


def effects(rows, masks):
    """Paired marginal changes conditional on the other checks already present."""
    by_set = {v: k for k, v in masks.items()}
    deltas = {}
    for name, parts in masks.items():
        for factor in sorted(parts):
            simpler = by_set[parts - {factor}]
            d = compare(rows, simpler, name)
            deltas.setdefault(factor, {})[simpler] = dict(
                with_check=name, gained=d["fixed"], lost=d["hurt"],
                tokens=d["tokens_after"]-d["tokens_before"],
                units=round(d["units_after"]-d["units_before"], 4))
    return deltas


def select(natural, controlled, rules, probes, dev, transfer):
    verify(natural, rules)
    verify(controlled, rules, probes)
    a, b = natural["plan"], controlled["plan"]
    if (dev == transfer or set(a["splits"]) != {dev, transfer}
            or any(a[k] != b[k] for k in ("engine", "generic", "system", "fingerprint", "policy",
                                           "thinking", "limits", "concurrency", "limit"))
            or natural["result"]["tools"] != controlled["result"]["tools"]
            or any(b["tasks"].get(k) != v for k, v in a["tasks"].items())):
        raise ValueError("incompatible evaluation protocols")
    return screen(rules, pairs(natural, dev), pairs(natural, transfer), pairs(controlled))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("natural", "controlled", "rules", "probes", "out"):
        parser.add_argument("--"+arg, type=Path, required=True)
    parser.add_argument("--development", required=True)
    parser.add_argument("--transfer", required=True)
    args = parser.parse_args()
    rules = read(args.rules)
    natural = collect(args.natural, rules)
    controlled = collect(args.controlled, rules, args.probes)
    result = select(natural, controlled, rules, args.probes, args.development, args.transfer)
    args.out.mkdir(parents=True, exist_ok=False)
    for name, value in (("decisions", result["decisions"]), ("next", result["next_rules"])):
        (args.out / (name+".json")).write_text(json.dumps(value, ensure_ascii=False, indent=2)+"\n")
    print("Queued for retest", [r["name"] for r in result["next_rules"][1:]])


if __name__ == "__main__":
    main()
