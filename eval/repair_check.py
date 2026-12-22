"""Post-hoc note check on training inputs only. Never rewrite the locked audit."""
import argparse
from collections import defaultdict

from repair_grade import BASE, task
from repair_loop import ask, revise
from run_series import Session, compact, usage
from series_cases import check, load

INSTRUCTION = """Check whether a reusable note contradicts any of its original problem contracts.
For a concrete conflict choose one listed input id that exposes it, predict its required result,
explain why the note misleads, and narrow the method in Chinese (80 characters, keep useful checks,
no names, code or literal examples). If no contradiction, return {"id":0}.
Only JSON {"id":int,"expected":value,"reason":"short","note":"revised method"}.
"""


def sources(rounds):
    history = defaultdict(list)
    previous = {}
    for row in rounds:
        for slot, note in row["notes"].items():
            if previous.get(slot) != note:
                check(row["passed"], "unverified source")
                history[slot].append(row["name"])
        previous = row["notes"]
    return history


def evidence(note, names):
    answers, problems = {}, []
    for name in names:
        src, cases, _ = task(name)
        contract = src.split('"""')[1].split("Example")[0].strip()
        inputs = {}
        for args, expected in cases:
            if len(compact(args)) <= 120:
                idx = len(answers)+1
                inputs[idx] = args
                answers[idx] = expected
        problems.append(dict(contract=contract, inputs=inputs))
    return INSTRUCTION+compact(dict(note=note, problems=problems)), answers


def verify(reply, answers, note, names):
    if not isinstance(reply, dict) or type(reply.get("id")) is not int:
        return "invalid"
    if reply["id"] == 0:
        return "no_conflict_reported"
    if reply["id"] not in answers or "expected" not in reply or (
            compact(reply["expected"]) != compact(answers[reply["id"]])):
        return "prediction_failed"
    new = revise({1: note}, dict(slot=1, note=reply.get("note")), True, names, 1)
    if new[1] == note or not str(reply.get("reason", "")).strip():
        return "invalid"
    return "prediction_verified"


def review(session, rounds):
    # Session normally reserves historical costs only for replay. The follow-up
    # shares its live token ceiling with the completed experiment as well.
    session.prior = list(load(BASE/"receipts.json")["calls"].values())
    session.spent = usage(session.prior)["tokens"]
    train = session.deck["train"]
    check([row["name"] for row in rounds] == train, "training order")
    history = sources(rounds)
    statuses = {}
    check(len(history) <= session.cfg["notes"], "extra slot")
    check(session.opts["mentor_thinking"] == "high", "requires high")
    for slot, names in history.items():
        note = rounds[-1]["notes"][slot]
        prompt, answers = evidence(note, names)
        spent = usage(session.prior+list(session.calls.values()))["units"]
        check(spent+session.opts["task_budget"] <= session.opts["limit"], "combined units")
        response = ask(session, "check-"+slot, prompt, True)
        statuses[slot] = verify(response, answers, note, train)
    report = dict(sources=dict(history), status=statuses, **usage(session.calls.values()))
    session.finish(report)
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--live", action="store_true", help="allow billed model calls")
    args = parser.parse_args()
    session = Session(args.live, base=BASE, run_name="m3f-loop-check", prior=("receipts.json",),
                      receipt_file="check.json")
    print(review(session, load(BASE/"receipts.json")["report"]["rounds"]))
