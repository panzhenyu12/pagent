"""Check public metadata only. No source retrieval, code execution or model calls."""
from collections import Counter
import csv
from hashlib import sha256
import json
from pathlib import Path
import sys

PLAN = Path(__file__).with_name("experiments")/"m3e/series.json"


def verify(plan, rows):
    by_id = {row["vul_id"]:row for row in rows}
    projects, ids, categories = set(), set(), Counter()
    for seq in plan["series"]:
        category = seq["category"]
        categories[category] += 1
        if [t["stage"] for t in seq["tasks"]] != ["learn","revise","holdout"]:
            raise ValueError("incomplete sequence")
        for task in seq["tasks"]:
            key, project = task["id"], task["project"].casefold()
            row = by_id[key]
            if (row["repo_slug"].casefold()!=project or row["cwe_id"]!=category or
                    not all(row[k].strip() for k in ("human_patch","failing_tests","cve_id"))):
                raise ValueError("unverified metadata "+key)
            if project in projects or key in ids:
                raise ValueError("cross-sequence reuse "+key)
            projects.add(project)
            ids.add(key)
    if len(categories)!=2 or set(categories.values())!={2}:
        raise ValueError("unbalanced sequences")
    return dict(series=dict(categories), projects=len(projects), cases=len(ids))


if __name__=="__main__":
    path = Path(sys.argv[1])
    plan = json.loads(PLAN.read_text())
    if sha256(path.read_bytes()).hexdigest()!=plan["sha256"]:
        raise ValueError("dataset changed")
    with path.open(newline="",encoding="utf8") as file:
        print(verify(plan,csv.DictReader(file)))
