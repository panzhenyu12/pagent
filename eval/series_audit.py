"""Post-hoc format sensitivity analysis. Does not change the locked score."""
import json
from run_series import ARMS, DECK, PANEL, TRACE, grade, load, parse, retrieve


def normalize(raw):
    data = parse(raw)
    if not isinstance(data,dict):
        return {}
    for k in ("red","green"):
        x = data.get(k)
        if isinstance(x,list) and len(x)==1 and isinstance(x[0],str):
            data[k] = x[0]
    p = data.get("probes")
    if isinstance(p,list) and all(v in ("Y","N") for v in p):
        data["probes"] = "".join(p)
    return data


def audit():
    saved = load(TRACE)
    cells = {}
    for label,task,arms in zip("ABC",load(DECK),ARMS,strict=True):
        for arm in arms:
            key = label+"-"+arm
            raw = saved["calls"][key+"-answer"]["Text"]
            selection = saved["calls"][key+"-read"]["Text"]
            trace = retrieve(task,selection,load(PANEL)["max_reads"])
            normalized = normalize(raw)
            alt = grade(task,trace,json.dumps(normalized))
            probes = normalized.get("probes")
            gold = task["truth"]["probes"]
            hits = sum(i<len(probes) and x==probes[i] for i,x in enumerate(gold)) if isinstance(probes,str) else 0
            checks = alt["checks"]
            cells[key] = dict(versions=checks["red"] and checks["green"],
                              hits=hits,possible=len(gold),exact_probes=checks["probes"],
                              normalized_pass=alt["passed"])
    return cells


if __name__=="__main__":
    print(json.dumps(audit(),ensure_ascii=False,indent=2))
