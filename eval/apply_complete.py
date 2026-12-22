"""Exploratory upper-bound check on C, with shared unfiltered evidence."""
import json
import sys

from run_series import live_name
from series_cases import ROOT

from run_apply import (BASE, Revision, Session, check, compact, load, parse, prompt,
                       retained, retrieve, score, usage, vocab)


def project(proposals,labels):
    """Remove contradicted positives only. Never add a missing positive or counterexample."""
    if not isinstance(proposals,list):
        return []
    keep = []
    for item in proposals:
        if not isinstance(item,dict) or not isinstance(item.get("accept"),list):
            continue
        key = item.get("when")
        if not isinstance(key,str) or key not in labels:
            continue
        examples = labels[key]
        if not all(isinstance(x,str) and x in examples for x in item["accept"]):
            continue
        keep.append(dict(item,accept=[x for x in item["accept"] if examples[x]]))
    return keep


def recover(training,proposals):
    prior = Revision()
    notes = {"none":prior}
    history = {}
    for version,task in zip(("v1","v2"),training,strict=True):
        history[version] = labels = vocab(task)
        candidates = project(proposals[version],labels)
        new,_ = prior.revise(candidates,labels,version)
        retained(prior,new,history)
        notes[version] = prior = new
    return notes


def run(live=False):
    folder = ROOT/"runs"/"stream"/live_name("m3f-apply") if live else BASE
    primary = load(folder/"receipts.json")
    session = Session(live,base=BASE,run_name="m3f-apply-full",prior=(),receipt_file="complete.json")
    check(session.opts==primary["options"] and session.pin==primary["inputs"],"profile or panel changed")
    calls = primary["calls"]
    proposals = {v:parse(calls[v]["Text"]) for v in ("v1","v2") if calls[v]["Stop"]=="end_turn"}
    notes = recover(session.deck[:2],proposals)
    task = session.deck[2]
    # No gold-based routing. Include distractors, exactly once for the three arms.
    keys = list(task["index"])
    trace = retrieve(task,compact(keys),len(keys))
    jobs = [("full-"+arm,prompt(task,rev,trace),False) for arm,rev in notes.items()]
    spent = usage(calls.values())
    check(len(jobs)==3 and len(calls)==17,"unexpected request count")
    session.cfg["token_limit"] -= spent["tokens"]
    check(spent["units"]+len(jobs)*session.opts["task_budget"]<=session.opts["limit"],"unit reserve")
    outputs = session.batch(jobs)
    trials = {}
    for arm,rev in notes.items():
        key = "full-"+arm
        cell = score(task,rev,trace,outputs[key])
        receipt = session.calls[key]
        cell["passed"] &= receipt["Stop"]=="end_turn"
        trials[arm] = dict(**cell,**usage([receipt]),rules=rev.snapshot())
    total = usage(session.calls.values())
    check(total["units"]+spent["units"]<=session.opts["limit"],"unit cap")
    report = dict(trials=trials,reads=trace["reads"],requests=len(session.calls),
                  including_main=spent["tokens"]+total["tokens"],**total)
    session.finish(report)
    return report


if __name__=="__main__":
    check(sys.argv[1:] in ([],["--live"]),"expected --live or offline replay")
    print(json.dumps(run("--live" in sys.argv),ensure_ascii=False,indent=2))
