"""Summarize the saved test outcomes and actual provider usage without billed calls."""
from collections import Counter
import json

from repair_grade import BASE
from run_series import usage
from series_cases import check, load


def summarize(payload):
    report, calls = payload["report"], payload["calls"]
    rounds, pairs = report["rounds"], report["pairs"]
    dataset = load(BASE/"deck.json")
    check([r["name"] for r in rounds] == dataset["train"], "training order")
    check(all([p[arm]["name"] for p in pairs] == dataset["audit"]
              for arm in ("none", "learned")), "audit order")

    def account(prefix, names):
        group = [calls[prefix+"-"+name] for name in names]
        bill = Counter()
        for call in group:
            bill.update(call["Usage"])
        return dict(requests=len(group), **usage(group), output=bill["output"],
                    reasoning=bill["reasoning"], truncated=sum(c["Stop"] != "end_turn" for c in group))

    def solves(prefix, rows):
        for row in rows:
            check(row["tokens"] == usage([calls[prefix+"-"+row["name"]]])["tokens"], "solve cost")
        return dict(passed=sum(row["first"]["passed"] for row in rows),
                    tested=sum("total" in row["first"] for row in rows),
                    cited=sum(bool(row["used"]) for row in rows),
                    **account(prefix, [row["name"] for row in rows]))

    previous = {}
    changes = []
    for row in rounds:
        notes = row["notes"]
        check(row["passed"] == row.get("retry", row["first"])["passed"], "repair status")
        check(row["passed"] or notes == previous, "failed repair promoted")
        changes.append([k for k, v in notes.items() if previous.get(k) != v])
        previous = notes
    stats = dict(learn=solves("learn", rounds),
                 review=account("review", dataset["train"]),
                 none=solves("none", [p["none"] for p in pairs]),
                 learned=solves("learned", [p["learned"] for p in pairs]))
    check(sum(row["requests"] for row in stats.values()) == len(calls), "unaccounted call")
    check(sum(row["tokens"] for row in stats.values()) == report["tokens"], "total cost")
    return dict(**stats, changes=changes, retries=sum("retry" in r for r in rounds),
                recovered=sum(r["passed"] and not r["first"]["passed"] for r in rounds),
                **usage(calls.values()))


if __name__ == "__main__":
    print(json.dumps(summarize(load(BASE/"receipts.json")), indent=2))
