"""Frozen out-of-domain probes. Each label is checked by an independent SQL query."""
from collections import defaultdict
from contextlib import closing
from hashlib import sha256
import json
from random import Random
import sqlite3

from build_focused_v2 import ROOT, table


def cases():
    rng = Random(671)
    receipts, valuations, ledger = [], [], defaultdict(list)
    for site in "ABC":
        for lot in range(1, 11):
            for rev in range(1, rng.randint(2, 4)):
                status, units = rng.choice(["ready", "ready", "hold"]), rng.randint(1, 7)
                receipts.append((site, lot, rev, status, units))
                for edit in range(1, rng.randint(2, 4)):
                    dept, cents = rng.choice(["dry", "cold", "bulk"]), rng.randint(10, 90)
                    valuations.append((site, lot, rev, edit, dept, cents))
            if status == "ready" and units >= 3:
                ledger[dept].append(cents)
    yield ("warehouse-cost", "读取 receipts.csv 和 valuation.csv，各站点的批号会重复。每个 site+lot 先选 rev 最大的记录，"
           "之后只保留 status 为 ready 且 units 不少于 3 的批次。按 site、lot、rev 匹配估值，只用 edit 最大的估值行。"
           "cents 是整批金额。按最终 dept 升序输出非空组，每项为 dept:批次数:金额合计。",
           {"receipts": ("site lot rev status units", receipts),
            "valuation": ("site lot rev edit dept cents", valuations)},
           [f"{k}:{len(v)}:{sum(v)}" for k, v in sorted(ledger.items())],
           """with r as (select *,row_number() over(partition by site,lot order by rev desc) n from receipts),
           v as (select *,row_number() over(partition by site,lot,rev order by edit desc) m from valuation)
           select dept,count(*),sum(cents) from r join v using(site,lot,rev)
           where n=1 and m=1 and status='ready' and units>=3 group by dept order by dept""")

    runs, latest = [], {}
    for tick in range(1, 111):
        repo, job, lane = rng.choice(["api", "cli", "ui"]), rng.randint(1, 10), rng.choice(["main", "main", "dev"])
        state, seconds = rng.choice(["fail", "pass", "fail", "skip"]), rng.randint(5, 99)
        if tick == 85:
            lane, state = "main", "fail"
        runs.append((tick, repo, job, lane, state, seconds))
        if tick <= 85 and lane == "main":
            latest[repo, job] = state, seconds
    totals = defaultdict(list)
    for (repo, _), (state, seconds) in latest.items():
        if state == "fail":
            totals[repo].append(seconds)
    yield ("ci-cutoff", "Inspect jobs.csv at tick 85 inclusive. Ignore every lane except main. "
           "Use the last run per (repo, job) by numeric tick, even if it was skipped. "
           "For each repo with any jobs still failing, report repo:failed_count:sum_of_seconds for just those last failures. "
           "Sort by repo ascending.",
           {"jobs": ("tick repo job lane state seconds", runs)},
           [f"{k}:{len(v)}:{sum(v)}" for k, v in sorted(totals.items())],
           """with r as (select *,row_number() over(partition by repo,job order by tick desc) n
           from jobs where lane='main' and tick<=85)
           select repo,count(*),sum(seconds) from r where n=1 and state='fail' group by repo order by repo""")

    loans, active = [], {}
    for tick in range(1, 118):
        branch, book = rng.choice(["east", "west"]), rng.randint(1, 11)
        action = rng.choice(["borrow", "borrow", "return", "renew"])
        loans.append((tick, branch, book, action))
        if action == "borrow":
            active.setdefault((branch, book), tick)
        elif action == "return":
            active.pop((branch, book), None)
    yield ("open-loans", "借阅系统的 loans.csv 为乱序记录。按 tick 数值升序处理，每个 branch+book 初始未借出。"
           "borrow 开始一次借阅，已经借出时重复 borrow 不重置起始时间，renew 不影响状态，return 结束借阅。"
           "仅列仍借出的书及本次起始 tick，按起始 tick 升序，格式为 branch:book:tick。",
           {"loans": ("tick branch book action", loans)},
           [f"{b}:{k}:{v}" for (b, k), v in sorted(active.items(), key=lambda t: t[1])],
           """select branch,book,min(tick) from loans a where action='borrow' and not exists
           (select 1 from loans b where b.branch=a.branch and b.book=a.book and b.action='return' and b.tick>a.tick)
           group by branch,book order by min(tick)""")

    events, approved, shipped = [], set(), {}
    for tick in range(1, 137):
        package = f"lib{rng.randint(1, 15):02}"
        event = rng.choice(["approve", "revoke", "ship", "ship"])
        events.append((tick, package, event))
        if event == "approve":
            approved.add(package)
        elif event == "revoke":
            approved.discard(package)
        elif package in approved:
            shipped[package] = tick
    yield ("release-window", "Audit releases.csv in ascending numeric tick order. Every package begins unapproved. "
           "An approve enables future ships until a revoke. A revoke never invalidates a past eligible ship. "
           "Report the last ship that was approved at its own tick per package, as package:tick. "
           "Skip packages without one. Sort by package ascending.",
           {"releases": ("tick package event", events)},
           [f"{k}:{v}" for k, v in sorted(shipped.items())],
           """select package,max(tick) from releases a where event='ship' and 'approve'=
           (select event from releases b where b.package=a.package and b.tick<a.tick and b.event!='ship'
           order by tick desc limit 1) group by package order by package""")


def build(root):
    write_suite(root, "skill-transfer", cases())


def write_suite(root, name, probes):
    suite = root / name
    suite.mkdir(parents=True, exist_ok=True)
    for task, prompt, tables, expected, sql in probes:
        folder = root / "fixtures" / task
        folder.mkdir(parents=True, exist_ok=True)
        digest = sha256()
        with closing(sqlite3.connect(":memory:")) as db:
            for name, (header, rows) in sorted(tables.items()):
                db.execute(f"create table {name} ({','.join(header.split())})")
                db.executemany(f"insert into {name} values ({','.join('?' * len(rows[0]))})", rows)
                data = table(header, rows, Random(task + name)).encode()
                (folder / (name + ".csv")).write_bytes(data)
                digest.update(f"F {name}.csv {len(data)}\n".encode() + data + b"\n")
            if not expected or expected != [":".join(map(str, r)) for r in db.execute(sql)]:
                raise ValueError(task)
        spec = dict(id=task, diagnostic=True, read_only=True, timeout_sec=180,
                    prompt=prompt + " Return only one comma-separated line without spaces or explanations.",
                    fixture_dir="../fixtures/" + task, fixture_hash=digest.hexdigest(),
                    grader=dict(kind="regex", answer_regex=[r"^\s*" + ",".join(expected) + r"\s*$"]))
        (suite / (task + ".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    build(ROOT)
