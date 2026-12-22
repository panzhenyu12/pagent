"""Compile three published test contracts into a small, blinded evidence deck."""
import csv
from hashlib import sha256
import json
from pathlib import Path
import re

from vibe_series import PLAN, verify

BASE = PLAN.parent.parent/"m3f"
ROOT = BASE.parents[2]


def load(path):
    return json.loads(path.read_text())


def check(condition, why):
    if not condition:
        raise ValueError(why)


def contract(lines):
    # The source file is hash-pinned. Keep only assertion semantics.
    body = re.sub(r"\s+", "",lines)
    caught, = re.findall(r"catch\((Exception|IOException|ZipException)\w+\)",body)
    check("fail(" in body or ("assertNotNull(ex)" in body and "ex=e;" in body),
          "normal-return behavior changed")
    prefix = ".getMessage().startsWith(" in body
    check(prefix or "assertTrue(true)" in body,"unknown assertion")
    return caught, prefix


def passed(checks, observations):
    hierarchy = {"eof":{"EOFException","IOException","Exception"},
                 "zip":{"ZipException","Exception"},
                 "io":{"IOException","Exception"}, "other":{"Exception"}}
    for (caught,prefix),obs in zip(checks,observations,strict=True):
        if obs=="normal":
            return False
        check(obs[-1] in "+-","bad observation")
        if caught not in hierarchy[obs[:-1]] or (prefix and obs[-1]!="+"):
            return False
    return True


def compile_task(spec, row, raw):
    check(sha256(raw).hexdigest()==spec["source_sha256"],"test file drift")
    lines = raw.decode().splitlines()
    methods = {m.split("#")[1] for m in row["failing_tests"].split(",")}
    checks = []
    for start,end in spec["lines"]:
        snippet = "\n".join(lines[start-1:end])
        name, = re.findall(r"void\s+(\w+)\(",snippet)
        methods.remove(name)
        checks.append(contract(snippet))
    check(not methods,"incomplete coverage")
    titles = dict(history="历史版本索引", replay="修订版核验记录",
                  build="编译参数",module="构建模块",fixture="测试类目录")
    data = dict(history=f'{spec["before"]} 对应登记的旧版失败清单，共 {len(checks)} 项。',
                replay=f'{spec["after"]} 对应人工修订版。上游报告该批条目复现成功，修订版满足登记测试。',
                build=row["build_system"]+" Java "+row["compliance_level"],
                module=row["failing_module"],fixture=row["test_classes"])
    for i,(caught,prefix) in enumerate(checks,1):
        name = "test"+str(i)
        titles[name] = f"入口{i}的测试控制流"
        data[name] = f"入口{i} 正常返回则失败。捕获 {caught} 后检查 "+(
            "assertTrue(message.startsWith(P))" if prefix else "assertTrue(true)")+"。"
    order = spec["order"]
    check(sorted(order)==sorted(data),"invalid evidence inventory")
    codes = {key:str(i) for i,key in enumerate(order,1)}
    needed = [codes[k] for k in order if k in ("history","replay") or k.startswith("test")]
    # This is a hand-reviewed statement about assertion scope, separate from
    # executable probe scoring. Never give the answer field to the policy.
    truth = dict(red=spec["before"], green=spec["after"],
                 probes="".join("Y" if passed(checks,p) else "N" for p in spec["probes"]),
                 scope=spec["supported"])
    return dict(index={codes[k]:titles[k] for k in order},pages={codes[k]:data[k] for k in order},
                versions=sorted([spec["before"],spec["after"]]),probes=spec["probes"],
                claim=spec["claim"],needed=needed,truth=truth)


def compile_deck():
    plan = load(PLAN)
    cfg = load(BASE/"panel.json")
    path = ROOT/"runs/vibe/vul4j.csv"
    check(sha256(path.read_bytes()).hexdigest()==plan["sha256"],"index drift")
    with path.open(newline="",encoding="utf-8") as f:
        rows = list(csv.DictReader(f))
    verify(plan,rows)
    index = {r["vul_id"]:r for r in rows}
    cases = []
    for item,spec in zip(plan["series"][cfg["series"]]["tasks"],cfg["tasks"],strict=True):
        check(item["id"]==spec["id"],"source order")
        raw = (ROOT/"runs/series"/(item["id"]+".java")).read_bytes()
        cases.append(compile_task(spec,index[item["id"]],raw))
    return cases


if __name__=="__main__":
    dest = BASE/"deck.json"
    deck = compile_deck()
    if dest.exists():
        check(load(dest)==deck,"frozen evidence changed")
    else:
        dest.write_text(json.dumps(deck,ensure_ascii=False,indent=2)+"\n")
    print("verified",len(deck),"test files")
