"""Recompute eligibility, accounting and lineage. Never calls a provider."""
import argparse
from collections import Counter
import json

from build_stream import DIR, digest, load
from compare_review import cost, tokens
from evolve_stream import GENERIC, ROUNDS, SIZE, run
from stream_calls import Ledger, write

SNAP = DIR/"results.json"


def require(ok, msg):
    if not ok:
        raise ValueError(msg)


def check_cost(row, calls):
    usage = Counter(row["usage"])
    require(min(usage.values()) >= 0 and usage["reasoning"] <= usage["output"]
            and row["calls"] == calls and row["tokens"] == tokens(usage)
            and row["units"] == round(cost(usage), 1), "inconsistent cost")
    return usage


def check_side(side, draft, n):
    require(side["n"] == n and 0 <= side["strict"] <= side["content"] <= n-side["incomplete"] <= n,
            "invalid pass counts")
    require(side["errors"] == draft["errors"] and 0 <= side["fixed"] <= draft["errors"]
            and 0 <= side["hurt"] <= draft["content"], "invalid repair counts")
    # Truncations and unparseable drafts can become correct without being counted as content fixes.
    require(0 <= side["content"]-draft["content"]+side["hurt"]-side["fixed"]
            <= n-draft["content"]-draft["errors"], "unexplained change")
    return check_cost(side, n if side is draft else 2*n)


def check_pair(row, n, audit, same=False):
    d, a, b = (row[k] for k in ("draft", "control", "candidate"))
    first = check_side(d, d, n)
    require(not d["fixed"] and not d["hurt"], "draft cannot self-repair")
    bill = check_side(a, d, n)
    second = check_side(b, d, n)
    require(first <= bill and first <= second, "missing draft cost")
    lost = row["lost"]
    require(max(0, a["content"]-b["content"]) <= lost <= min(a["content"], n-b["content"]),
            "impossible paired loss")
    better = (b["strict"] > a["strict"] and b["content"] > a["content"] and not lost
              and b["units"] <= a["units"]*(1.10 if audit else 1.20))
    expected = better and (b["fixed"] > a["fixed"] if audit else row["valid"])
    require(expected == row["passed"], "incorrect selection")
    if same:
        require(a == b and not lost, "duplicate strategy mismatch")
        return bill
    return bill+second-first


def validate(report):
    require(report["suite"] == digest((DIR/"suite.json").read_text()), "changed suite")
    cfg = report["config"]
    require(cfg["rounds"] == len(report["rounds"]) == ROUNDS and cfg["k"] == 1, "wrong round count")
    rule = digest(GENERIC)
    seed = report["seed"]
    bill = check_side(seed, seed, SIZE)
    for i, row in enumerate(report["rounds"], 1):
        require(row["round"] == i and row["old"] == rule, "broken lineage")
        require(row["valid"] == (row["old"] != row["new"]), "wrong proposal status")
        bill += check_pair(row, SIZE, False)
        bill += check_cost(row["mentor"], 1)
        if row["passed"]:
            rule = row["new"]
    count = SIZE + ROUNDS*(3*SIZE+1)
    require(check_cost(report["training"], count) == bill and rule == report["final"], "training mismatch")
    require(set(report["audit"]) == {"audit-a", "audit-b"}, "missing audit")
    same = rule == digest(GENERIC)
    for panel in report["audit"].values():
        bill += check_pair(panel, 20, True, same)
        count += 20*(2 if same else 3)
    require(report["stable"] == all(a["passed"] for a in report["audit"].values()), "unproven promotion")
    require(check_cost(report["total"], count) == bill and cost(bill) <= cfg["limit"], "billing mismatch")


def summarize(report):
    rounds = report["rounds"]
    print("advanced", [row["round"] for row in rounds if row["passed"]])
    for name, groups in [("train", rounds), *[(k,[v]) for k,v in report["audit"].items()],
                         ("combined audits", list(report["audit"].values()))]:
        for side in ("draft", "control", "candidate"):
            total = Counter()
            for group in groups:
                total.update({k: v for k,v in group[side].items() if k != "usage"})
            print(name, side, dict(total))
    print("stable", report["stable"], "all calls", report["total"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-runs", metavar="RUN", help="also regrade all local receipts")
    parser.add_argument("--export", action="store_true", help="save the validated numeric snapshot")
    args = parser.parse_args()
    if args.export and not args.verify_runs:
        parser.error("export requires local receipts")
    load()
    if args.verify_runs:
        ledger = Ledger(args.verify_runs, None, None, offline=True)
        measured = run(ledger)
        validate(measured)
        if args.export:
            write(SNAP, measured)
    saved = json.loads(SNAP.read_text())
    validate(saved)
    if args.verify_runs:
        require(saved == measured, "local receipts differ")
    summarize(saved)
