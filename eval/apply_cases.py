"""Compile only assertion summaries from the pinned regression tests."""
import csv
from hashlib import sha256
import json
import re

from series_cases import ROOT, check, load
from vibe_series import PLAN, verify

BASE = PLAN.parent.parent/"m3f-apply"


def source(name,expected):
    raw = (ROOT/"runs/series3"/name).read_bytes()
    check(sha256(raw).hexdigest()==expected,"test source drift")
    return raw.decode().splitlines()


def contracts(spec,row):
    lines = source(spec["file"],spec["sha256"])
    start,end = spec["lines"]
    body = re.sub(r"\s+","","".join(lines[start-1:end]))
    method = row["failing_tests"].split("#")[1]
    check(method+"(" in body,"wrong test")
    if "loop" in spec["order"]:
        check("for(String[]aTestData:testData)" in body and
              "if(!result.equals(expected)){fail(" in body,"loop assertion")
        pages = dict(loop="逐一检查表中每个样例，用每项自己的预期值。",
                     compare="实际字符串与预期字符串不相等就失败。")
        return pages,["文本精确相等","文本精确相等"],[["loop","compare"]]*2,False,lambda a,b:(a=="甲",b=="乙")
    if "outer" in spec["order"]:
        check(all(x in body for x in ("expected=QueryExecutionException.class",
              "getRootCause(e)","instanceofSAXParseException","assertEquals(",
              "except.getMessage()","throwe;")),"exception checks")
        pages = dict(outer="方法声明预期指定的外层异常，并重新抛出捕获的异常。",
                     root="从外层异常取最深根因，断言它是指定根因类型的实例。",
                     message="断言上一步提取对象的消息与预期字符串精确相等。")
        def matches(a,b,c):
            return a in ("本类","子类"), b in ("本类","子类"), c=="甲"
        return pages,["异常预期","异常预期","文本精确相等"],[["outer"],["root"],["root","message"]],True,matches
    helper = source(spec["helper"],spec["helper_sha256"])
    definition = "".join(helper[231:239])
    check("int numCols, int numRows" in definition and "columns.size(), numCols" in definition
          and "rows.size(), numRows" in definition,"helper order")
    check("assertNotNull(row)" in body and "assertNotNull(row.getCell(1))" in body
          and "assertEquals(row.getCell(1).value," in body,"cell assertions")
    cols,rows = re.findall(r"assertProjectCreated\(project,(\d+),(\d+)\)",body)[0]
    pages = dict(call=f"调用规模检查，传入项目及两个参数（{cols}，{rows}）。",
                 helper="规模检查定义依次接收列数和行数，分别检查实际数量相等，其他前提现已满足。",
                 objects="要求首行存在且第二个单元格非空。",
                 value="要求该单元格的值与文本甲精确相等。")
    return pages,["跨层取值",None,"文本精确相等"],[["call","helper"],["objects"],["value"]],False,lambda a,b,c:(a==rows+"×"+cols,b=="齐全",c=="甲")


def compile_task(spec,row):
    evidence,conditions,requirements,scope,test = contracts(spec,row)
    labels = dict(history="旧版本索引",replay="修订核验",module="模块名",build="编译参数",
                  loop="样例遍历",compare="比较断言",outer="外层检查",root="根因提取和类型",
                  message="消息断言",call="规模检查调用",helper="规模检查定义",objects="对象检查",
                  value="内容断言")
    pages = dict(history=spec["before"]+" 为登记测试失败的旧版本。",
                 replay=spec["after"]+" 为上游报告满足登记测试的修订版。",
                 module=row["failing_module"],build=row["build_system"]+" Java "+row["compliance_level"],
                 **evidence)
    check(sorted(spec["order"])==sorted(pages),"incomplete inventory")
    ids = {str(i):key for i,key in enumerate(spec["order"],1)}
    refs = [i for i,k in ids.items() if k in evidence]
    versions = [i for i,k in ids.items() if k in ("history","replay")]
    checks = []
    for probe in spec["probes"]:
        check(len(probe)==len(conditions)==len(spec["columns"]),"invalid row")
        bits = test(*(x.removesuffix("副本") for x in probe))
        checks.append("".join("Y" if x else "N" for x in bits))
    truth = dict(red=spec["before"],green=spec["after"],scope=scope,
                 probes="".join("N" if "N" in x else "Y" for x in checks))
    return dict(index={i:labels[k] for i,k in ids.items()},pages={i:pages[k] for i,k in ids.items()},
                needed=refs+versions,refs=refs,version_refs=versions,columns=spec["columns"],
                legend=spec["legend"]+"副本与原文内容完全相同。",probes=spec["probes"],
                versions=sorted([spec["before"],spec["after"]]),claim=spec["claim"],
                conditions=conditions,checks=checks,truth=truth,
                sources=[[i for i,k in ids.items() if k in names] for names in requirements])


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
        check(item["id"]==spec["id"],"source order")
        deck.append(compile_task(spec,index[item["id"]]))
    return deck


if __name__=="__main__":
    deck = compile_deck()
    dest = BASE/"deck.json"
    if dest.exists():
        check(load(dest)==deck,"frozen deck drift")
    else:
        dest.write_text(json.dumps(deck,ensure_ascii=False,indent=2)+"\n")
    print("Verified",len(deck),"test contracts")
