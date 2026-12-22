"""Reconcile traces, report all costs, then score only the matched panel."""
from collections import Counter
from hashlib import sha256
import json
import sys
import re

from compare_review import cost, tokens
from vibe_data import extract_sample, selection, HOME, HERE, Ledger, fingerprint, panel, requests, require, write
from vibe_grade import GRADES
from vibe_run import ARMS, BIN, CONFIG, TRIALS, jobs


def load(path):
    return json.loads(path.read_text())


def first_path(commands, diff):
    # Post hoc proxy only. A mention does not prove the agent read the evidence.
    paths = set(re.findall(r"^diff --git a/(.+?) b/",diff,re.M))
    return next((n for n,cmd in enumerate(commands,1) if any(p in cmd for p in paths)),None)


def record(key, text, gold_patch):
    base = TRIALS/key
    receipt = load(base/"receipt.json")
    result = load(GRADES/key/"result.json")
    require(receipt["key"] == result["key"] == key and receipt["image"] == result["image"],
            "trial identity "+key)
    require(receipt["trace"]==fingerprint(base/"trace.jsonl") and
            receipt["prompt"]==sha256(text.encode()).hexdigest() and
            receipt["patch"]==fingerprint(base/"edit.diff"),"modified trial "+key)
    usage = Counter()
    commands, stops = [], []
    for line in (base/"trace.jsonl").read_text().splitlines():
        event = json.loads(line)
        if step := event.get("step"):
            usage.update(step["usage"])
            stops.append(step["stop_reason"])
        for call in event.get("message",{}).get("tool_calls",[]):
            require(call["name"]=="shell","unexpected tool")
            commands.append(call["arguments"].get("command",""))
    calls = len(commands)
    require(usage==Counter(receipt["usage"]),"usage mismatch "+key)
    require(calls>=receipt["calls"],"tool mismatch "+key)
    return dict(**result, usage=dict(usage), calls=receipt["calls"], requested=calls,
                first_path=first_path(commands,gold_patch),
                steps=len(stops), truncated="max_tokens" in stops,
                guard=receipt["guard"], failed=receipt["failed"], patch=receipt["patch"],
                harness=receipt["harness"], trace=receipt["trace"])


def collect():
    manifest, extracts = requests()
    require(manifest==load(HERE/"sources.json"),"source drift")
    ledger = Ledger("vibe-extraction",BIN,CONFIG,offline=True)
    tasks = panel()
    selected = selection(tasks)
    notes = extract_sample(ledger,extracts,selected)
    patches = {t['instance_id']:t['patch'] for t in panel(['instance_id','repo','patch'])}
    rows = {}
    for i in sorted(selected):
        t = tasks[i]
        gold = load(GRADES/f"{i:02d}-gold"/"result.json")
        rows[i] = dict(id=t["instance_id"],gold=gold,extraction=notes[i]["Usage"],
                         note_sha=sha256(notes[i]["Text"].encode()).hexdigest())
    for key,task,text in jobs(tasks,notes,selected):
        idx,arm = key.split("-")
        rows[int(idx)][arm] = record(key,text,patches[task['instance_id']])
    unused = [dict(extraction=n["Usage"]) for i,n in notes.items() if i not in selected]
    return dict(options=ledger.opts, rows=list(rows.values()), unused_count=len(unused),
                unused_extraction=totals(unused,"extraction"))


def totals(rows,arm):
    usage = Counter()
    for row in rows:
        usage.update(row["extraction"] if arm=="extraction" else row[arm]["usage"])
    return dict(tokens=tokens(usage),units=round(cost(usage),2),**dict(usage))


def compare(rows,arm):
    outcomes = Counter()
    for row in rows:
        prev = row["none"]["match"]
        now = row[arm]["match"]
        outcomes["win" if now>prev else "loss" if prev>now else "tie"] += 1
    return dict(passed=sum(row[arm]["match"] for row in rows),
                calls=sum(row[arm]["calls"] for row in rows),
                **dict(outcomes),**totals(rows,arm))


def summary(report):
    rows = report["rows"]
    require(rows and len(rows)==len({r["id"] for r in rows}),"panel")
    require(len({r[a]["harness"] for r in rows for a in ARMS})==1,"harness drift")
    matched = []
    for row in rows:
        require(all(row[a]["image"]==row["gold"]["image"] for a in ARMS),"image drift")
        if row["gold"]["match"] and all(row[a]["code"] not in (125,137) for a in ARMS):
            matched.append(row)
    def group(subset):
        return dict(n=len(subset),extraction=totals(subset,"extraction"),
                    **{a:compare(subset,a) for a in ARMS})
    all_rows = group(rows)
    charged = sum(r["tokens"] for a,r in all_rows.items() if a!="n")
    charged += report.get("unused_extraction",{}).get("tokens",0)
    return dict(paired=group(matched),all_attempts=all_rows,charged_tokens=charged)


if __name__=="__main__":
    path = HERE/"results.json"
    if "--collect" in sys.argv:
        report = collect()
        report["summary"] = summary(report)
        write(path,report)
    else:
        report = load(path)
        require(report["summary"]==summary(report),"summary drift")
    print(json.dumps(report["summary"],indent=2))
