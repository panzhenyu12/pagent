"""Offline audit of one full-context reading check. No provider requests."""
import json

from run_apply import BASE, Revision, check, compact, load, parse, prompt, retrieve, score, usage
from stream_calls import digest


def run():
    task = load(BASE/"deck.json")[-1]
    trace = retrieve(task,compact(list(task["index"])),len(task["index"]))
    expected = digest("False"+prompt(task,Revision(),trace))
    original = load(BASE/"complete.json")
    reading = load(BASE/"reading.json")
    check(reading["options"]["policy"]==original["options"]["policy"],"different model")
    results = {}
    for opts,resp in [(original["options"],original["calls"]["full-none"]),
                      (reading["options"],reading["response"])]:
        check(resp["digest"]==expected and not resp["Failed"],"unmatched prompt")
        verdict = score(task,Revision(),trace,resp["Text"])
        rows = parse(resp["Text"])["rows"]
        matched = sum(a==b for row,truth in zip(rows,task["checks"],strict=True)
                      for a,b in zip(row["check"],truth,strict=True))
        bill = usage([resp])
        results[opts["thinking"]] = dict(
            conditions=matched,possible=sum(map(len,task["checks"])),hits=verdict["hits"],
            checks=verdict["checks"],passed=verdict["passed"] and resp["Stop"]=="end_turn",
            output=resp["Usage"]["output"],reasoning=resp["Usage"].get("reasoning",0),
            over_output=resp["Usage"]["output"]>opts["max_tokens"],
            over_budget=bill["units"]>min(opts["task_budget"],opts["limit"]),**bill)
    return results


if __name__=="__main__":
    print(json.dumps(run(),indent=2))
