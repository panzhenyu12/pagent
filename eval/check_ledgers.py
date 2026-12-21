"""Recompute long-form training answers independently using SQLite (stdlib)."""
import csv
import json
import re
import sqlite3
from pathlib import Path

ROOT = Path(__file__).resolve().parent


def check(task, query, separator=":"):
    path = ROOT / "tasks" / f"{task}.json"
    if not path.exists():
        path = ROOT / "focused" / f"{task}.json"
    spec = json.loads(path.read_text())
    folder = path.parent / spec["fixture_dir"]
    db = sqlite3.connect(":memory:")
    for path in sorted(folder.glob("*.csv")):
        with path.open() as f:
            rows = csv.reader(f)
            columns = ['"' + col.replace('"', '""') + '"' for col in next(rows)]
            db.execute(f'CREATE TABLE "{path.stem}" ({",".join(columns)})')
            db.executemany(
                f'INSERT INTO "{path.stem}" VALUES ({",".join("?" for _ in columns)})',
                rows,
            )
    if task == "replay-series":
        db.execute("CREATE TABLE base(patch)")
        db.executemany("INSERT INTO base VALUES (?)", [(p,) for p in (folder / "base.txt").read_text().splitlines()])
    answer = ",".join(separator.join(map(str, row)) for row in db.execute(query))
    db.close()
    verify(spec, answer)


def verify(spec, answer):
    task = spec["id"]
    if not re.fullmatch(spec["grader"]["answer_regex"][0], answer):
        raise ValueError(f"{task} disagrees with reference calculation: {answer}")
    print(f"{task}: ok")


if __name__ == "__main__":
    check("drain-ledger", """
        WITH losses AS (
          SELECT host, start_ms + duration_ms -
                 min(delete_ms + grace_ms, delete_ms + pre_ms + timeout_ms) AS loss
          FROM streams JOIN hosts USING(host)
          WHERE start_ms + 0 < delete_ms + pre_ms
        )
        SELECT host, count(*), sum(loss) FROM losses
        WHERE loss > 0 GROUP BY host ORDER BY host
    """)
    check("retry-ledger", """
        WITH ranked AS (
          SELECT *, row_number() OVER (PARTITION BY tenant,rid ORDER BY seq+0 DESC,hop+0 DESC) AS n
          FROM edge JOIN hops USING(tenant,rid,seq)
        )
        SELECT tenant, count(*), sum(cost_ms) FROM ranked
        WHERE n=1 AND env='prod' AND status LIKE '5%' GROUP BY tenant ORDER BY tenant
    """)
    check("relay-billing", """
        WITH ranked AS (
          SELECT *, row_number() OVER (PARTITION BY request ORDER BY attempt+0 DESC,hop+0 DESC) AS n
          FROM receipts JOIN charges USING(request,attempt)
        )
        SELECT service, count(*), sum(units) FROM ranked
        WHERE n=1 AND region='west' AND status LIKE '5%' GROUP BY service ORDER BY service
    """)
    check("replay-series", """
        SELECT patch, min(seq+0) AS activated FROM history h
        WHERE NOT (author='bot' AND change='release')
          AND patch NOT IN (SELECT patch FROM base)
          AND seq+0 > coalesce((SELECT max(seq+0) FROM history r
                               WHERE r.patch=h.patch AND r.change='revert'), 0)
        GROUP BY patch ORDER BY activated
    """, "@")
    check("drain-revisions", """
        WITH edits AS (
          SELECT job, end, row_number() OVER (PARTITION BY job ORDER BY rev+0 DESC) n
          FROM updates
        ), losses AS (
          SELECT node, coalesce(edits.end, jobs.end) -
                 min("delete" + grace, "delete" + pre + timeout) AS loss
          FROM jobs JOIN nodes USING(node) LEFT JOIN edits ON jobs.job=edits.job AND n=1
          WHERE start + 0 < "delete" + pre
        )
        SELECT node, count(*), sum(loss) FROM losses
        WHERE loss>0 GROUP BY node ORDER BY node
    """)
    check("relay-switch", """
        WITH outcomes AS (
          SELECT *, first_value(status) OVER (
            PARTITION BY tenant,rid ORDER BY try_no+0 DESC
          ) AS final FROM requests
        ), assigned AS (
          SELECT tenant, rid, units, service, row_number() OVER (
            PARTITION BY tenant,rid,try_no ORDER BY from_time+0 DESC
          ) n FROM outcomes JOIN routes USING(tenant)
          WHERE from_time+0 <= at+0 AND status LIKE '5%' AND final LIKE '5%'
        )
        SELECT service, count(DISTINCT tenant || '/' || rid), sum(units)
        FROM assigned WHERE n=1 GROUP BY service ORDER BY service
    """)
    folder = ROOT / "fixtures" / "replay-branches"
    with (folder / "upstream.csv").open() as f:
        skip = set(tuple(row) for row in list(csv.reader(f))[1:])
    with (folder / "log.csv").open() as f:
        events = list(csv.DictReader(f))
    # Reconstruct each patch separately from its chronological subsequence.
    kept = []
    for patch in {r["patch"] for r in events}:
        live = {"A": None, "B": None}
        for row in sorted(events, key=lambda r: int(r["sequence"])):
            if row["patch"] != patch:
                continue
            b = row["branch"]
            if row["operation"] in ("drop", "revert"):
                live[b] = None
            elif row["operation"] == "apply" or live["A" if b == "B" else "B"] is not None:
                live[b] = live[b] or int(row["sequence"])
        for b, seq in live.items():
            if seq and (b, patch) not in skip:
                kept.append((seq, f"{b}/{patch}@{seq}"))
    verify(json.loads((ROOT / "focused/replay-branches.json").read_text()),
           ",".join(item for _, item in sorted(kept)))
