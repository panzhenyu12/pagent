"""Check M3b content repairs and costs without sharing raw prompts or answers."""
import argparse
from collections import Counter
import csv
import json
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory

from build_outcomes import CASES, FOLLOWUP, LOCATED
from replay_m3c import ROOT, collect, pairs_for, read, verify
from review_audit import batch, compare, verify_specs

DIR = ROOT / "experiments/m3-outcomes"
SAVED = DIR / "results.json"
RUN = ROOT.parent / "runs/m3-outcomes"
RULES = {"": ("outcomes", "dev-outcomes", "rules.json", "probes.json", CASES),
         "v2-": ("outcome-pages", "dev-retries", "followup.json", "followup-probes.json", FOLLOWUP),
         "v3-": ("outcome-pages", "dev-located", "located.json", "located-probes.json", LOCATED)}
SIGNALS = {"unknown_seq", "superseded_row", "excluded_row", "wrong_outcome", "missing_outcome", "failed_command"}
ERRORS = {"extra", "missing", "both"}
KINDS = ERRORS | {"correct", "presentation", "duplicate", "unknown"}
NUMBERS = re.compile(r"[0-9]+(?:[\s,，、;；]+[0-9]+)*", re.ASCII)


def expected_ids(cases):
    """Independent oracle: descend by sequence, keep the first eligible event per key."""
    expected = {}
    for key, a, b, state, bad, _, _ in cases:
        with (ROOT / "fixtures" / key / (a + ".csv")).open() as f:
            rows = list(csv.DictReader(f))
        last = {}
        for r in sorted(rows, key=lambda r: -int(r["seq"])):
            if r["mode"] != "dry":
                last.setdefault((r[b], r[a]), r)
        expected[key] = {int(r["seq"]) for r in last.values() if r[state] == bad}
    return expected


def classify(answer, want, passed):
    value = answer.strip()
    standalone = bool(NUMBERS.fullmatch(value))
    if not standalone:
        lists = []
        for line in value.splitlines():
            item = line.strip()
            for tag in ("**", chr(96)):
                if item.startswith(tag) and item.endswith(tag):
                    item = item[len(tag):-len(tag)].strip()
            if NUMBERS.fullmatch(item):
                lists.append(item)
        if len(lists) != 1:
            if passed:
                raise ValueError("unparseable passing answer")
            return ["unknown", False]
        value = lists[0]
    ids = [int(n) for n in re.findall("[0-9]+", value)]
    got = set(ids)
    if passed and (want != got or len(ids) != len(want)):
        raise ValueError("answer conflicts with independently reconstructed state")
    if want != got:
        kind = "both" if want-got and got-want else "missing" if want-got else "extra"
    elif len(got) < len(ids):
        kind = "duplicate"
    else:
        kind = "correct" if passed else "presentation"
    return [kind, standalone]


def history():
    records = []
    base = read(DIR.parent / "m3-close/stability.json")["blocks"]
    for block, name in zip(base, ("confirm/m3-final/b01", "confirm/m3-final/b02", "m3-renew/r01"), strict=True):
        limits = {}
        for arm, data in block["arms"].items():
            folder = RUN.parent/name/arm
            flags = []
            for row in map(json.loads, (folder/"trials.jsonl").read_text().splitlines()):
                key, i = row["task_id"], row["trial_idx"]
                events = list(map(json.loads, (folder/"traces"/f"{key}_t{i}.jsonl").read_text().splitlines()))
                steps = [e["step"] for e in events if e.get("step")]
                grade = data["rows"][key][i]
                if (int(row["grade"]["passed"]) != grade[0] or len(steps) != row["steps"]
                        or sum(s["usage"]["output"] for s in steps) != grade[4]):
                    raise ValueError("changed training trial")
                if any(s["stop_reason"] == "max_tokens" for s in steps):
                    flags.append([key, i])
            limits[arm] = sorted(flags)
        records.append(limits)
    return records


def sample(prefix, controlled, binary):
    gate, _, _, probes, cases = RULES[prefix]
    folder = RUN / (prefix + ("controlled" if controlled else "natural"))
    other = {}

    def invoke(inputs, *options):
        return json.loads(subprocess.check_output([binary, *options], input=json.dumps(inputs), text=True))

    def expand(note, evidence):
        if "{outcome_evidence}" not in note:
            return note
        [result] = invoke([evidence], "-review-note", note)
        return result

    def both(inputs, current):
        alternate = "outcomes" if prefix else "outcome-pages"
        other["alternate"] = invoke(inputs, "-gate", alternate)
        return invoke(inputs, "-gate", current)

    data = collect(folder, controlled, gate, probes_file=DIR/probes, replay=both, expand=expand)
    data.update(other)
    expected, specs = expected_ids(cases), verify_specs(data["plan"])
    rules = data["plan"]["rules"]
    status = {key: [] for key in specs}
    for b in range(data["plan"]["k"]):
        for key in specs:
            status[key].append({})
            if controlled:
                answer = read(DIR/probes)[key]["draft"]
                status[key][b]["draft"] = classify(answer, expected[key], data["rows"][key][b]["draft"][0])
        for pos in range(int(controlled), len(rules)+1):
            trials, _ = batch(folder/f"b{b+1:02}-p{pos:02}", specs)
            for i, key in enumerate(sorted(specs)):
                name = "draft" if not pos else rules[(i+b+pos-1) % len(rules)]["name"]
                t, _ = trials[key]
                status[key][b][name] = classify(t["answer"], expected[key], t["grade"]["passed"])
    data["status"] = status
    return data


def snapshot():
    with TemporaryDirectory() as tmp:
        binary = Path(tmp)/"replay"
        subprocess.run(["go", "build", "-o", binary, "./eval/experiments/m3b-first/r09/replay"],
                       check=True, cwd=ROOT.parent)
        return {"limits": history(), **{prefix+name: sample(prefix, name == "controlled", binary)
                for prefix in RULES for name in ("natural", "controlled")}}


def audit(d, prefix, controlled):
    _, split, rules, probes, cases = RULES[prefix]
    verify(d, controlled, arms=read(DIR/rules), probes_file=DIR/probes, split=split, signals=SIGNALS)
    if (d["current"] != [row["reasons"] for row in d["result"]["on_demand"]["decisions"]]
            or d["status"].keys() != {c[0] for c in cases} or len(d["alternate"]) != len(d["current"])):
        raise ValueError("different route or tasks")
    pairs = pairs_for(d, fixed="conflict", signals=SIGNALS)
    if any(len(blocks) != d["plan"]["k"] for blocks in d["status"].values()):
        raise ValueError("invalid classification count")
    for j, p in enumerate(pairs):
        key = sorted(d["rows"])[j % len(d["rows"])]
        block = j // len(d["rows"])
        status = dict(d["status"][key][block])
        alt = d["alternate"][j]
        if alt == [] or set(alt or []) - SIGNALS or status.keys() != d["rows"][key][block].keys():
            raise ValueError("unexpected replay")
        for arm, (label, simple) in status.items():
            if label not in KINDS or type(simple) is not bool or (label == "correct") != bool(p[arm][0]):
                raise ValueError("content and grade disagree")
        for target, reasons in [("alternate", alt), ("frozen", p["frozen_reasons"])]:
            source = "conflict" if reasons else "draft"
            status[target], p[target] = status[source], p[source]
        if "prior" in p:
            prior = "prior" if p["frozen_reasons"] else "draft"
            p["prior_routed"], status["prior_routed"] = p[prior], status[prior]
        p.update(status=status, key=key)
    return pairs


def content(pairs, arm):
    errors = [p for p in pairs if p["status"]["draft"][0] in ERRORS]
    simple = [p for p in errors if p["status"]["draft"][1]]
    def fixes(rows):
        return sum(p["status"][arm][0] in {"correct", "presentation"} for p in rows)
    return dict(errors=len(errors), repaired=fixes(errors), strict=sum(p[arm][0] for p in errors),
                plain=len(simple), plain_repaired=fixes(simple),
                broken=sum(p["status"]["draft"][0] in {"correct", "presentation"}
                           and p["status"][arm][0] in ERRORS for p in pairs))


def report(data):
    previous = read(DIR.parent/"m3-close/stability.json")["blocks"]
    for block, limits in zip(previous, data["limits"], strict=True):
        if limits.keys() != block["arms"].keys():
            raise ValueError("missing limit evidence")
        for arm, entries in limits.items():
            if entries != [list(k) for k in sorted(set(map(tuple, entries)))]:
                raise ValueError("duplicated limit evidence")
            rows = block["arms"][arm]["rows"]
            print(arm, "generation limits", len(entries), "passed", sum(rows[k][i][0] for k, i in entries))
    first = data["natural"]["plan"]
    for prefix in RULES:
        other = data[prefix+"natural"]["plan"]
        if (first["rules"][1]["rule"] != other["rules"][1]["rule"]
                or any(first[k] != other[k] for k in ("policy", "thinking", "limits", "k", "limit",
                                                       "concurrency", "system", "fingerprint", "generic"))):
            raise ValueError("different model, prompt or budgets")
    if data["v3-natural"]["plan"]["rules"][-1]["rule"] != first["rules"][1]["rule"] + " {outcome_evidence}":
        raise ValueError("expected only the source locator to change")
    used = set()
    for prefix in RULES:
        name = prefix+"natural"
        plan = data[name]["plan"]
        if used.intersection(plan["tasks"]):
            raise ValueError("reused validation tasks")
        used.update(plan["tasks"])
        for kind in ("natural", "controlled"):
            d = data[prefix+kind]
            if any(d["plan"][k] != plan[k] for k in ("engine", "policy", "thinking", "limits", "system",
                                                       "fingerprint", "tasks", "splits", "concurrency", "limit")):
                raise ValueError("conditions differ")
            pairs = audit(d, prefix, kind == "controlled")
            print(prefix+kind, "paid", d["result"]["total"]["tokens"], "triggered",
                  sum(bool(r) for r in d["current"]), "draft", dict(Counter(p["status"]["draft"][0] for p in pairs)))
            for arm in ("draft", "generic", "prior", "prior_routed", "conflict", "frozen", "alternate"):
                if arm not in pairs[0]:
                    continue
                m = compare(pairs, "draft", arm)
                print(arm, m["passed_after"], "fixed", m["fixed"], "hurt", m["hurt"],
                      m["tokens_after"], m["units_after"], content(pairs, arm))
            if kind == "natural":
                for split, keys in plan["splits"].items():
                    subset = [p for p in pairs if p["key"] in keys]
                    print(split, [sum(p[a][0] for p in subset) for a in ("draft","generic","conflict","frozen")],
                          content(subset, "frozen"))
                gains = [sum(p["frozen"][0]-p["draft"][0] for p in pairs if p["key"] != k) for k in plan["tasks"]]
                print("leave one task out net", min(gains), max(gains))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", action="store_true")
    parser.add_argument("--export", type=Path)
    args = parser.parse_args()
    data = snapshot() if args.export else read(SAVED)
    if set(data) != {"limits"} | {p+n for p in RULES for n in ("natural", "controlled")}:
        raise ValueError("incomplete snapshot")
    report(data)
    if args.verify_runs and snapshot() != data:
        raise ValueError("trace mismatch")
    if args.export:
        text = json.dumps(data, ensure_ascii=False, indent=2)
        text = re.sub(r"\[\s*\d+(?:,\s*\d+)+\s*\]", lambda m: json.dumps(json.loads(m[0])), text)
        args.export.write_text(text+"\n")


if __name__ == "__main__":
    main()
