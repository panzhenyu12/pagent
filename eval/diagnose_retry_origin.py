"""Diagnose synthetic aggregation omissions using scores and visible tool output."""
from collections import defaultdict
import csv
import json
from pathlib import Path
import re

from compare_rg import load_run

ROOT = Path(__file__).resolve().parent
RUNS = ROOT.parent / "runs/m3b-first"
FIXTURE = ROOT / "fixtures/retry-origin"


def latest(file, width, order):
    saved = {}
    with (FIXTURE / file).open() as src:
        records = csv.reader(src)
        next(records)
        for line, row in enumerate(records, 2):
            key = tuple(row[:width])
            if key not in saved or int(row[order]) > int(saved[key][1][order]):
                saved[key] = line, row
    return saved


def eligible():
    reports = latest("reports.csv", 3, 3)
    return {
        tuple(row[:3]): (line, *reports[tuple(row[:3])])
        for line, row in latest("attempts.csv", 2, 2).values()
        if row[-1] == "live" and int(row[-2]) in (429, 503)
    }


def summarize(rows, omit=None):
    groups = defaultdict(list)
    for key, (_, _, row) in rows.items():
        if key != omit:
            groups[row[-2]].append(int(row[-1]))
    return ",".join(f"{k}:{len(v)}:{sum(v)}" for k, v in sorted(groups.items()))


def stale_and_missing(rows, answer):
    """Test one narrower counterfactual, without inferring the model's private steps."""
    with (FIXTURE / "reports.csv").open() as src:
        reader = csv.reader(src)
        next(reader)
        for line, report in enumerate(reader, 2):
            key = tuple(report[:3])
            if key not in rows:
                continue
            attempt_line, latest_line, current = rows[key]
            if int(report[3]) >= int(current[3]):
                continue
            replaced = rows | {key: (attempt_line, line, report)}
            for omit in rows:
                if omit != key and summarize(replaced, omit) == answer:
                    yield dict(stale=key, stale_line=line, latest_line=latest_line, omitted=omit)


def diagnose(folder, trial):
    rows = eligible()
    answer = trial.get("answer", "").strip()
    expected = summarize(rows)
    spec = json.loads((ROOT / "focused-v2/retry-origin.json").read_text())
    if not all(re.search(expr, expected) for expr in spec["grader"]["answer_regex"]):
        raise ValueError("recomputation disagrees with label")
    matches = [key for key in rows if summarize(rows, key) == answer]
    # Require exact CSV records, including the last field, to avoid counting
    # partial matches (e.g. a duration of 2 inside a duration of 26).
    events = (folder / "traces" / Path(trial["trace_path"]).name).read_text().splitlines()
    messages = [json.loads(e).get("message", {}) for e in events]
    results = [r for m in messages for r in m.get("tool_results", []) if not r.get("is_error")]
    def shown(text):
        return {line.rsplit(":", 1)[-1].strip() for line in text.splitlines()}

    visible = set().union(*(shown(r["content"]) for r in results))
    required = {",".join(row) for _, _, row in rows.values()}
    rg = [shown(r["content"]) for r in results if r["tool_name"] == "rg_search"]
    counts = {}
    for file in ("attempts", "reports"):
        source = (FIXTURE / (file + ".csv")).read_text().splitlines()
        counts[file] = [sum(line in visible for line in source), len(source)]
    evidence = dict(eligible=len(rows), latest_reports_visible=len(required & visible),
                    last_search_covered_all=bool(rg and required <= rg[-1]), visible=counts)
    if len(matches) != 1:
        return dict(evidence, omitted=None, combined=list(stale_and_missing(rows, answer)))
    key = matches[0]
    source, line, report = rows[key]
    return dict(evidence, omitted=key, attempt_line=source, report_line=line,
                group=report[-2], ms=int(report[-1]))


def failures():
    folders = [RUNS / f"r{n:02d}" / side for n in range(1, 4) for side in ("control", "candidate")]
    for folder in [RUNS / "stability/original", *folders]:
        for (task, i), trial in load_run(folder).items():
            if task == "retry-origin" and not trial["grade"]["passed"]:
                yield str(folder.relative_to(RUNS)), i, diagnose(folder, trial)


if __name__ == "__main__":
    for name, idx, evidence in failures():
        print(name, idx, json.dumps(evidence))
