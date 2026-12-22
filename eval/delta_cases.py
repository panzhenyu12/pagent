"""Compile a blinded deck from hash-pinned, already published test assertions."""
import csv
from hashlib import sha256
import json
import re

from series_cases import ROOT, check, load
from vibe_series import PLAN, verify

BASE = PLAN.parent.parent/"m3f-delta"


def inspect(spec,row,raw):
    check(sha256(raw).hexdigest()==spec["sha256"],"test file drift")
    source = raw.decode().splitlines()
    methods = {m.split("#")[1] for m in row["failing_tests"].split(",")}
    pages,expected = {},[]
    if "helper" in spec:
        a,b = spec["helper"]
        helper = "".join(source[a-1:b])
        check("void assertMalformedRequest" in helper and "fail(" in helper and
              "catch (IllegalArgumentException" in helper,"helper changed")
        pages["helper"] = "辅助检查要求抛出指定异常，正常返回时失败。"
    for i,(start,end) in enumerate(spec["lines"],1):
        body = "\n".join(source[start-1:end])
        method, = re.findall(r"void\s+(\w+)\(",body)
        methods.remove(method)
        if "@Test(expected =" in body:
            check("expected = ServletException.class" in body,"annotation")
            info = "注解指定预期异常类型，无消息断言。"
            expected.append("exception")
        elif "assertMalformedRequest(" in body:
            n = body.count("assertMalformedRequest(")
            m = body.count(".isEqualTo(")
            check("helper" in pages and m==body.count("assertThat(")>0,"mixed checks")
            info = f"调用辅助检查 {n} 次，另有 {m} 次返回值精确相等断言。"
            expected.append("mixed")
        else:
            value, = re.findall(r'assertEquals\(\s*"([^"]+)"\s*,\s*req.getForwardUrl\(\)\s*\)',body)
            check(value not in expected,"expected distinct return values")
            expected.append(value)
            info = "仅断言实际返回值与"+("甲","乙")[i-1]+"完全相等。"
        pages["test"+str(i)] = "入口"+str(i)+" "+info
    check(not methods,"missing registered tests")
    return pages,expected


def contract(expected):
    if set(expected)=={"exception"}:
        return (["异常预期"], "每行依次为三个入口的异常观察。",
                lambda p:len(p)==3 and all(x in ("本类","子类") for x in p))
    if set(expected)=={"mixed"}:
        return (["异常预期","精确相等"],
                "每行依次是辅助检查和返回值检查的观察，分别适用于所有入口的每次同类检查。",
                lambda p:len(p)==2 and p[0] in ("本类","子类") and p[1]=="完全相同")
    check(len(set(expected))==2,"value contract")
    return (["精确相等"], "每行按两个入口的顺序列出实际返回值或抛异常。甲与乙为不同字符串。同值副本是内容相同的新对象。",
            lambda p:[v.removesuffix("同值副本") for v in p]==["甲","乙"])


def compile_task(spec,row,raw):
    tests,expected = inspect(spec,row,raw)
    kinds,legend,evaluate = contract(expected)
    if "异常预期" in kinds:
        legend += "本类和子类相对指定异常类型而言，正常表示没有抛出异常。"
    if "mixed" in expected:
        legend += "仅前缀表示预期字符串后还多出文字。"
    pages = dict(history=f'{spec["before"]} 是上游登记失败用例的原版本。',
                 replay=f'{spec["after"]} 是上游报告满足登记测试的修订版本。',
                 build=row["build_system"]+" Java "+row["compliance_level"],
                 module=row["failing_module"],**tests)
    titles = dict(history="历史版本索引",replay="修订核验",build="编译参数",module="构建模块",
                  helper="公共辅助检查")
    keys = spec["order"]
    check(sorted(keys)==sorted(pages),"index drift")
    ids = {str(i):key for i,key in enumerate(keys,1)}
    index = {k:titles.get(v,"入口"+v[4:]+"的断言") for k,v in ids.items()}
    needed = [k for k,v in ids.items() if v not in ("build","module")]
    truth = dict(red=spec["before"],green=spec["after"],scope=spec["supported"],
                 probes="".join("Y" if evaluate(p) else "N" for p in spec["observations"]))
    return dict(index=index,pages={k:pages[v] for k,v in ids.items()},needed=needed,
                versions=sorted((spec["before"],spec["after"])),claim=spec["claim"],
                probes=spec["observations"],legend=legend,kinds=kinds,truth=truth)


def compile_deck():
    plan,cfg = load(PLAN),load(BASE/"panel.json")
    path = ROOT/"runs/vibe/vul4j.csv"
    check(sha256(path.read_bytes()).hexdigest()==plan["sha256"],"index drift")
    with path.open(newline="",encoding="utf-8") as f:
        rows = list(csv.DictReader(f))
    verify(plan,rows)
    index = {r["vul_id"]:r for r in rows}
    deck = []
    for item,spec in zip(plan["series"][cfg["series"]]["tasks"],cfg["tasks"],strict=True):
        key = item["id"]
        check(key==spec["id"],"order changed")
        raw = (ROOT/"runs/series2"/(key+".java")).read_bytes()
        deck.append(compile_task(spec,index[key],raw))
    return deck


if __name__=="__main__":
    deck = compile_deck()
    path = BASE/"deck.json"
    if path.exists():
        check(load(path)==deck,"frozen evidence drift")
    else:
        path.write_text(json.dumps(deck,ensure_ascii=False,indent=2)+"\n")
    print("verified",len(deck),"projects")
