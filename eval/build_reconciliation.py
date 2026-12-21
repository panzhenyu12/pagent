"""Generate a separate diagnostic split, with independently supplied ledger totals."""
import argparse
from contextlib import closing
from hashlib import sha256
import json
from pathlib import Path
from random import Random
import sqlite3


def cases():
    for seed, (n, groups, lo, hi) in enumerate([
        (16, 3, 1, 200), (38, 4, -999, 3000), (56, 5, 20, 9999), (74, 6, -9000, 9999)
    ], 810):
        task = f"ledger-{n}"
        rng = Random(seed)
        rows = [(rng.choice("ABCDEF"[:groups]), rng.randint(lo, hi)) for _ in range(n)]
        data = ("dept,cents\n" + "".join(f"{k},{v}\n" for k, v in rows)).encode()
        # The statement is computed directly from transactions, independently
        # of the per-department SQL results. It contains no department answers.
        total = sum(v for _, v in rows)
        with closing(sqlite3.connect(":memory:")) as db:
            db.execute("create table ledger(dept text, cents int)")
            db.executemany("insert into ledger values (?, ?)", rows)
            parts = list(db.execute("select dept,count(*),sum(cents) from ledger group by dept order by dept"))
        if sum(p[1] for p in parts) != n or sum(p[2] for p in parts) != total:
            raise ValueError(task)
        answer = ",".join(f"{k}:{count}:{amount}" for k, count, amount in parts + [("合计", n, total)])
        spec = {
            "id": task, "diagnostic": True, "read_only": True, "timeout_sec": 150,
            "prompt": "读取 ledger.csv，每行一笔交易，负数为退款，按原符号计入。按 dept 分组，"
                      "按部门名升序输出 部门:笔数:金额小计，单位为整数分。"
                      f"银行对账单共 {n} 笔，净额 {total} 分，末尾另加 合计:总笔数:总金额，直接抄录对账单的两项数字。"
                      "各项用英文逗号分隔，仅输出一行，不加空格、引用、代码块或解释。",
            "fixture_dir": "../fixtures/" + task,
            "fixture_hash": sha256(f"F ledger.csv {len(data)}\n".encode() + data + b"\n").hexdigest(),
            "grader": {"kind": "regex", "answer_regex": [r"^\s*" + answer + r"\s*$"]},
        }
        yield spec, data


def build(folder):
    folder.mkdir()
    split = folder / "tasks"
    split.mkdir()
    for spec, data in cases():
        path = split / spec["fixture_dir"]
        path.mkdir(parents=True)
        (path / "ledger.csv").write_bytes(data)
        (split / (spec["id"] + ".json")).write_text(json.dumps(spec, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("folder", type=Path, help="new output directory")
    build(parser.parse_args().folder)
