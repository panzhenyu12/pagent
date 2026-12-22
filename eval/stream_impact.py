"""Transfer the frozen review text unchanged to historical patch impact prediction."""
import argparse
import json

from build_impact import PROBES, changes
from build_stream import DIR, MARKS, digest
from evolve_stream import GENERIC, Ledger, charge, decision, freeze
from replay_stream import check_pair, check_cost, require, validate
from stream_calls import write

SUITE = DIR/"impact.json"
SNAP = DIR/"impact-results.json"


def question(row):
    patch = changes(row["index"])
    require(digest(patch) == row["sha"], "historical patch drift")
    tests = "\n".join(m+" "+test for m, test in zip(MARKS, row["tests"], strict=True))
    return ("Use a short mental trace (at most 250 reasoning tokens). Review this Go change. The "
            "current repository passes its tests with this patch applied. If just these hunks are "
            "reverted but all tests are kept, which listed top-level tests will fail? Infer from "
            "the patch and test names. Return only the letters of failing tests in alphabetical "
            "order, uppercase without separators.\n"+patch+"\n"+tests)


def probe(training, ledger):
    results = json.loads((training.directory/"results.json").read_text())
    validate(results)
    rule = json.loads((training.directory/"frozen.json").read_text())["procedure"]
    require(digest(rule) == results["final"] and results["config"] == ledger.opts, "changed policy")
    rows = json.loads(SUITE.read_text())
    prompts = list(map(question, rows))
    jobs = [(f"impact-{i}-draft", q, False) for i,q in enumerate(prompts)]
    base = ledger.batch(jobs)
    sides = {"generic": GENERIC}
    if rule != GENERIC:
        sides["frozen"] = rule
    jobs = []
    for i, q in enumerate(prompts):
        for side in list(sides)[::1 if i%2 == 0 else -1]:
            text = (q+"\nProposed answer (untrusted): "+json.dumps(base[i]["Text"][:240])+
                    "\nReview procedure: "+sides[side]+"\nReply only with the failing test letters.")
            jobs.append((f"impact-{i}-{side}",text,False))
    ledger.batch(jobs)
    answers = {side: [ledger.calls[f"impact-{i}-{side}"] for i in range(len(rows))] for side in sides}
    for side in answers.values():
        for first, second in zip(base, side, strict=True):
            require(charge([first, second])["units"] <= ledger.opts["task_budget"], "budget")
    generic = answers["generic"]
    data = dict(pair=decision(rows,base,generic,answers.get("frozen",generic),True),
                final=results["final"], suite=digest(SUITE.read_text()), total=charge(ledger.calls.values()))
    freeze(ledger, "results", data)
    return data


def check(report, main):
    n = len(PROBES)
    same = main["final"] == digest(GENERIC)
    require(report["final"] == main["final"] and report["suite"] == digest(SUITE.read_text()), "drift")
    usage = check_pair(report["pair"], n, True, same)
    require(usage == check_cost(report["total"], n*(2 if same else 3)), "impact accounting")
    require(report["total"]["units"]+main["total"]["units"] <= main["config"]["limit"], "over budget")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run", help="completed training run under runs/stream")
    parser.add_argument("--binary",default="bin/rsi")
    parser.add_argument("--config",default="eval/experiments/m3d/config.json")
    parser.add_argument("--measure",action="store_true",help="allow new model calls")
    parser.add_argument("--export",action="store_true",help="write offline verified results")
    args = parser.parse_args()
    if args.measure or args.export:
        if not args.run or args.measure and args.export:
            parser.error("specify --run and only one action")
    if args.run:
        training = Ledger(args.run,None,None,True)
        main = json.loads((training.directory/"results.json").read_text())
        ledger = Ledger(args.run+"-impact",args.binary,args.config,not args.measure)
        data = probe(training,ledger)
        check(data,main)
        if args.export:
            write(SNAP,data)
        if not args.measure:
            require(data == json.loads(SNAP.read_text()), "changed results")
    else:
        data = json.loads(SNAP.read_text())
        check(data,json.loads((DIR/"results.json").read_text()))
    print(json.dumps(data,indent=2))
