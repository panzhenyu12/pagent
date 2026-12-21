"""Independently recompute the frozen v2 labels from shuffled files with SQLite."""
import csv
import json
from pathlib import Path
import sqlite3

from check_ledgers import verify

ROOT = Path(__file__).resolve().parent / "focused-v2"


def calculate(task, db):
    if task in {"connection-bursts", "auth-recovery", "tool-validation"}:
        db.execute("""
            create view requests as select session,turn,
              sum(status='connect') as errors, max(call) as last,
              max(case when status='connect' then call end) as fetch,
              max(case when status='401' then call end) as denied,
              max(case when status='bad_shape' then call end) as invalid,
              coalesce(max(case when status='ok' then call end),0) as ok
            from events group by session,turn""")
        if task == "connection-bursts":
            return db.execute("""select session,sum(errors),count(*),sum(last=fetch)
                from requests where errors>0 group by session order by session""")
        if task == "auth-recovery":
            return db.execute("""select session,sum(ok>denied),sum(last=denied),sum(last>denied and ok<denied)
                from requests where denied is not null group by session order by session""")
        return db.execute("""select session||'/'||turn||'@'||invalid from requests
            where invalid>ok order by session,turn""")
    if task.startswith("retry-"):
        key, where = ("tenant", "status between 500 and 599") if task == "retry-boundary" else ("cause", "status in (429,503)")
        return db.execute(f"""
            with a as (select *,row_number() over(partition by tenant,rid order by attempt desc) as r from attempts),
                 b as (select *,row_number() over(partition by tenant,rid,attempt order by seq desc) as s from reports)
            select {key},count(*),sum(ms) from a join b using(tenant,rid,attempt)
            where r=1 and s=1 and env='live' and {where} group by 1 order by 1""")
    if task.endswith("-cutoff"):
        compare = "<=" if task == "shutdown-cutoff" else ">"
        return db.execute(f"""
            with j as (select jobs.*, "delete"+pre as term, "delete"+min(grace,pre+timeout) as stop,
                  start+ttl as expiry, coalesce((select end from edits e where e.id=jobs.id and e.pool=jobs.pool
                  order by rev desc limit 1), jobs.end) as finish from jobs join pools using(pool))
            select pool,count(*),sum(finish-min(stop,expiry)) from j where start<term
              and finish>min(stop,expiry) and stop {compare} expiry group by pool order by pool""")
    select_seq = "min" if task == "replay-first" else "max"
    return db.execute(f"""
        select branch || '/' || patch || '@' || {select_seq}(seq) from history h
        where not(author='auto' and action='release') and action<>'undo'
        and not exists(select 1 from history e where e.branch=h.branch and e.patch=h.patch
                       and e.action='undo' and e.seq>h.seq)
        and not exists(select 1 from merged m where m.patch=h.patch and m.branch=h.branch)
        group by branch,patch order by {select_seq}(seq)""")


if __name__ == "__main__":
    for path in sorted(ROOT.glob("*.json")) + sorted((ROOT.parent / "trace-cases").glob("*.json")):
        db = sqlite3.connect(":memory:")
        spec = json.loads(path.read_text())
        for file in (ROOT / spec["fixture_dir"]).glob("*.csv"):
            with file.open() as f:
                reader = csv.reader(f)
                cols = [f'"{k}" numeric' for k in next(reader)]
                db.execute(f'create table "{file.stem}" ({",".join(cols)})')
                db.executemany(f'insert into "{file.stem}" values ({",".join("?" for _ in cols)})', reader)
        verify(spec, ",".join(":".join(map(str, row)) for row in calculate(spec["id"], db)))
        db.close()
