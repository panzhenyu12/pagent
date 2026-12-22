"""Continuous repair, test feedback, experience revision, then a frozen paired audit."""
import argparse
import re

from repair_grade import BASE, controls, grade, patch, task
from run_series import Session, compact, parse, usage
from series_cases import check

EDIT = 'Return only JSON {"line":int,"code":"replacement line without indentation","used":0}.'
SOLVE = """Fix one faulty line of this Python algorithm. Keep the algorithm and existing variables.
Check one decisive edge case. If a note fits, check its precondition against the source.
Set used to that note number, or 0 if none helped. """
LEARN = """Review the locked attempt and its executable test evidence. If it failed, give a new one-line fix against the original source in fix, otherwise null. Maintain up to four transferable method notes. Choose an existing slot to refine while preserving useful checks, or the next free slot. State when to apply, what to trace and a limiting case. No task names, answers, literals or code. Use slot 0 for no update. Only JSON:
{"fix":null or {"line":int,"code":"replacement without indentation"},"slot":int,"note":"一条可复用的中文方法，限八十字"}.
"""


def numbered(source):
    return "\n".join(f"{i} {line}" for i, line in enumerate(source.splitlines(), 1) if line)


def prompt(source, notes):
    return SOLVE+EDIT+"\nNotes: "+compact(notes)+"\n"+numbered(source)


def revise(notes, review, passed, names, capacity):
    if not passed or not isinstance(review, dict):
        return notes
    slot, note = review.get("slot"), review.get("note")
    if (type(slot) is not int or not 1 <= slot <= min(len(notes)+1, capacity)
            or not isinstance(note, str) or not 1 <= len(note.strip()) <= 100
            or re.search(r'[\n\r{};]', note) or any(name in note.lower() for name in names)):
        return notes
    return {**notes, slot: note.strip()}


def assess(name, data, edit):
    src, cases, _ = data
    candidate = patch(src, edit)
    if candidate is None:
        return dict(passed=False, invalid=True)
    result = grade(name, candidate, cases)
    return dict(passed=result["failed"] == 0, **result)


def ask(session, key, text, mentor=False):
    reply = session.batch([(key, text, mentor)])[key]
    return parse(reply) if session.calls[key]["Stop"] == "end_turn" else None


def solve(session, name, data, notes, arm):
    key = arm+"-"+name
    edit = ask(session, key, prompt(data[0], notes))
    score = assess(name, data, edit)
    used = edit.get("used") if isinstance(edit, dict) else None
    return dict(name=name, edit=edit, first=score, used=used if type(used) is int and used in notes else 0,
                tokens=usage([session.calls[key]])["tokens"])


def experiment(session):
    train, audit = session.deck["train"], session.deck["audit"]
    names = train+audit
    check(len(set(names)) == len(names) and train and audit, "empty or overlapping splits")
    check(session.opts["rounds"] == len(train), "round count")
    check(all(session.opts[k] == "high" for k in ("thinking", "mentor_thinking")), "requires high")
    data = {name: task(name) for name in names}
    original = {name: controls(name, data[name]) for name in names}
    notes, rounds, pairs = {}, [], []
    for name in train:
        row = solve(session, name, data[name], notes, "learn")
        feedback = dict(notes=notes, attempt=row["edit"], tests=row["first"],
                        original_failure=original[name]["example"])
        review = ask(session, "review-"+name,
                     LEARN+numbered(data[name][0])
                     +"\n"+compact(feedback), True)
        final = row["first"]
        if not final["passed"] and isinstance(review, dict) and review.get("fix"):
            final = row["retry"] = assess(name, data[name], review["fix"])
        notes = revise(notes, review, final["passed"], names, session.cfg["notes"])
        rounds.append(dict(**row, passed=final["passed"], notes=notes))
        print(name, row["first"]["passed"], final["passed"], len(notes), flush=True)
    for i, name in enumerate(audit):
        arms = [("none", {}), ("learned", notes)]
        pairs.append({arm: solve(session, name, data[name], context, arm)
                      for arm, context in (arms if i % 2 == 0 else reversed(arms))})
    report = dict(rounds=rounds, pairs=pairs, **usage(session.calls.values()))
    session.finish(report)
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--live", action="store_true", help="allow billed model calls")
    args = parser.parse_args()
    result = experiment(Session(args.live, base=BASE, run_name="m3f-loop", prior=()))
    print(result["tokens"], "tokens")
