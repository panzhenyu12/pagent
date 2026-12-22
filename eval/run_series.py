"""Bounded A -> B -> C experiment, with replay from compact public receipts."""
from collections import Counter
import json
import re
import sys

from compare_review import cost, tokens
from series_cases import BASE, check, load
from stream_calls import Ledger, digest, write

ARMS = (("none",),("none","v1"),("none","v1","v2"))
CONFIG = BASE/"config.json"
PANEL = BASE/"panel.json"
DECK = BASE/"deck.json"
TRACE = BASE/"receipts.json"


def compact(obj):
    return json.dumps(obj,ensure_ascii=False,separators=(",",":"))


def parse(text):
    try:
        return json.loads(text.strip().removeprefix("```json").removeprefix("```").removesuffix("```"))
    except ValueError:
        return None


def overview(task,note):
    return ("审核一组 Java 历史回归证据。要指出失败和通过的版本、判断每组假设观察能否通过整组测试、"
            "判断指定结论有无断言支持。版本代号 "+compact(task["versions"])+
            "。请判断以下说法。"+task["claim"]+(" 可参考并复核这条经验。"+note if note else ""))


def choose(task,note,limit):
    return (overview(task,note)+"\n证据目录 "+compact(task["index"])+
            f"\n一次选齐必要资料，每个编号实际调用一次 read_section，最多{limit}次。"
            '尽量少读。只输出按优先级排列的编号 JSON 数组，如 ["2","1"]。')


def read_section(task,key):
    return task["pages"].get(key,"编号不存在")


def retrieve(task,text,limit):
    request = parse(text)
    valid = isinstance(request,list) and 0<len(request)<=limit
    keys = [str(k) for k in request[:limit]] if isinstance(request,list) else []
    pages = []
    first = None
    for i,k in enumerate(keys,1):
        pages.append([k,read_section(task,k)])
        if first is None and set(task["needed"])<=set(keys[:i]):
            first = i
    return dict(pages=pages,first=first,reads=len(keys),repeats=len(keys)-len(set(keys)),
                valid=valid and all(k in task["pages"] for k in keys))


def answer(task,note,pages):
    special = ("zip 是该库自定义的 ZipException，" if any("zip" in obs for p in task["probes"] for obs in p)
               else "eof 是 java.io.EOFException，")
    return (overview(task,note)+"\n已读编号和内容 "+compact(pages)+
            "\n假设观察按入口编号顺序给出。normal 是正常返回，"+special+
            "io 是 IOException 本类，other 是无关的受检 Exception 子类。+ 表示消息以 P 开头并带后缀，"
            "- 表示消息不含 P。只判断已列断言，其余条件满足。观察 "+compact(task["probes"])+
            '\n仅输出 JSON，red 和 green 分别是失败和通过版本，probes 按观察顺序拼 Y 或 N，'
            'scope 为待核结论是否有依据的布尔值，cite 是支持全答的必要证据编号数组。')


def grade(task,trace,text):
    result = parse(text)
    if not isinstance(result,dict):
        result = {}
    cite = result.get("cite")
    cited = [str(c) for c in cite] if isinstance(cite,list) else []
    checks = {key:type(result.get(key)) is type(v) and result[key]==v
              for key,v in task["truth"].items()}
    checks["evidence"] = bool(trace["valid"] and trace["first"] and
                             set(cited)==set(task["needed"]) and len(cited)==len(set(cited)))
    return dict(passed=all(checks.values()),checks=checks)


def review(task,trace,resp,score,prev):
    feedback = dict(read=trace["pages"],selection=trace["reads"],complete_at=trace["first"],
                    submitted=resp[:450],checks=score["checks"],verified=task["truth"],
                    evidence=[task["pages"][k] for k in task["needed"]],
                    observations=task["probes"],claim=task["claim"])
    instruction = ("这是一次已经锁定作答的测试复盘。根据证据、得失和多余操作归纳可跨项目使用的方法。"
                   "只给下次审核员一条短中文经验，写明适用条件、优先读什么、哪些反证会改变结论、"
                   "何时停止。不要写项目、版本、题号、答案、证据编号、具体类名或原代码。"
                   "限120字，不使用数字或编号，只输出经验正文。")
    if prev:
        instruction += ("上一版经验写道，"+prev+"。根据本次反例修正过度概括，保留仍有效的部分。没有新证据就原样返回。")
    return instruction+compact(feedback)


def usage(receipts):
    bill = Counter()
    for r in receipts:
        bill.update(r["Usage"])
    return dict(tokens=tokens(bill),units=round(cost(bill),2))


def require_thinking(opts):
    for field in ("thinking","mentor_thinking"):
        check(opts.get(field) in {"low","medium","high"},field+" must explicitly enable thinking")


def live_name(run_name):
    # Keep historical, non-thinking manifests untouched.
    return run_name+"-reasoning"


class Session:
    def __init__(self,live,*,base=BASE,run_name="m3f-series",prior=("stopped.json","probe.json"),
                 receipt_file="receipts.json"):
        self.cfg = load(base/"panel.json")
        self.deck = load(base/"deck.json")
        config = base/("config.json" if live else "replay-config.json")
        self.prior = [] if live else [r for name in prior for r in load(base/name)["calls"].values()]
        check(all(not r["ID"].startswith("C-") for r in self.prior),"holdout already opened")
        self.spent = usage(self.prior)["tokens"]
        self.ledger = Ledger(live_name(run_name),"bin/rsi",str(config)) if live else None
        self.saved = None if live else load(base/receipt_file)
        self.opts = self.ledger.opts if live else self.saved["options"]
        self.calls = {}
        self.pin = digest(compact([self.cfg,load(config),self.deck]))
        if live:
            require_thinking(self.opts)
            marker = self.ledger.directory/"inputs.sha256"
            if not marker.exists():
                marker.write_text(self.pin)
            check(marker.read_text()==self.pin,"frozen inputs changed")
        else:
            check(self.saved["inputs"]==self.pin,"input drift")

    def batch(self,jobs,*,alternate=None):
        check(len(self.calls)+len(jobs)<=self.cfg.get("request_limit",14),"request ceiling")
        ledger = alternate if alternate is not None else self.ledger
        if ledger:
            opts = ledger.opts
            require_thinking(opts)
            # Reserve per dispatch, matching the configured concurrency.
            width = opts["concurrency"]
            if len(jobs)>width:
                results = {}
                for offset in range(0,len(jobs),width):
                    results.update(self.batch(jobs[offset:offset+width],alternate=alternate))
                return results
            # Reserve the UTF-8 byte count, a message allowance and max output
            # before dispatch. The provider usage receipt is authoritative.
            reserve = sum(len(t.encode())+128+opts["mentor_max_tokens" if m else "max_tokens"]
                          for _,t,m in jobs)
            check(self.spent+usage(self.calls.values())["tokens"]+reserve<=self.cfg["token_limit"],"reserve")
            bill = usage(self.calls.values())
            check(bill["units"]+len(jobs)*opts["task_budget"]<=opts["limit"],"unit reserve")
            receipts = ledger.batch(jobs)
            # Some gateways bill more completion tokens than requested.
            # Check the saved receipt before dispatching the next group.
            for (_,_,mentor),receipt in zip(jobs,receipts,strict=True):
                cap = opts["mentor_max_tokens" if mentor else "max_tokens"]
                check(receipt["Usage"]["output"]<=cap,"reported output exceeds requested cap")
        else:
            receipts = [self.saved["calls"][key] for key,_,_ in jobs]
        responses = {}
        for (key,text,mentor),r in zip(jobs,receipts,strict=True):
            check(key not in self.calls and r["ID"]==key and not r["Failed"] and
                  r["digest"]==digest(str(mentor)+text),"request drift")
            self.calls[key] = r
            responses[key] = r["Text"]
        bill = usage(self.calls.values())
        check(self.spent+bill["tokens"]<=self.cfg["token_limit"],"token cap")
        check(bill["units"]<=self.opts["limit"],"unit cap")
        return responses

    def finish(self,report):
        report["prior"] = usage(self.prior)
        report["prior"]["requests"] = len(self.prior)
        report["prior"]["reads"] = sum(
            retrieve(self.deck["ABC".index(r["ID"][0])],r["Text"],self.cfg["max_reads"])["reads"]
            for r in self.prior if r["ID"].endswith("-read"))
        report["combined_tokens"] = self.spent+report["tokens"]
        payload = dict(inputs=self.pin,options=self.opts,calls=self.calls,report=report)
        if self.ledger:
            dest = self.ledger.directory/"receipts.json"
            write(dest,payload)
        else:
            check(self.saved==json.loads(compact(payload)),"receipt mismatch")


def experiment(session,*,protocol=None):
    deck = protocol.deck if protocol else load(DECK)
    formulate = protocol.answer if protocol else answer
    evaluate = protocol.grade if protocol else grade
    notes = {"none":""}
    results, learning = {}, {}
    limit = session.cfg["max_reads"]
    for label,task,arms in zip("ABC",deck,ARMS,strict=True):
        keys = {arm:label+"-"+arm for arm in arms}
        # All prompts for a stage are fixed together. No sibling response in context.
        reads = session.batch([(key+"-read",choose(task,notes[arm],limit),False)
                               for arm,key in keys.items()])
        check(any(t.strip() for t in reads.values()),"no usable selections; stop before spending more")
        traces = {k:retrieve(task,reads[k+"-read"],limit) for k in keys.values()}
        finals = session.batch([(key+"-answer",formulate(task,notes[arm],traces[key]["pages"]),False)
                                for arm,key in keys.items()])
        for key in keys.values():
            trace = traces[key]
            receipts = [session.calls[key+s] for s in ("-read","-answer")]
            verdict = evaluate(task,trace,finals[key+"-answer"])
            verdict["passed"] &= all(r["Stop"]=="end_turn" for r in receipts)
            results[key] = dict(**verdict,**usage(receipts),
                                **{k:trace[k] for k in ("first","reads","repeats")})
        if label=="C":
            break
        # A learns from the sole trial. B revises only from the v1 trial.
        prev = arms[-1]
        key = keys[prev]
        version = "v"+str(len(notes))
        if protocol:
            notes[version],revision = protocol.revise(session,version,task,traces[key],
                                                       finals[key+"-answer"],results[key])
            learning[version] = dict(source=key,changed=notes[version]!=notes[prev],
                                     **revision,**usage([session.calls[version]]))
            continue
        job = review(task,traces[key],finals[key+"-answer"],results[key],notes[prev])
        lesson = session.batch([(version,job,True)])[version].strip()
        check(session.calls[version]["Stop"]=="end_turn" and 0<len(lesson)<=240 and
              not re.search(r"VUL4J|CWE-|https?://|(?:Zip|IO)Exception|[0-9]|plexus|zt-zip|rdf4j",lesson,re.I),
              "invalid lesson; inspect receipt without retry")
        notes[version] = lesson
        learning[version] = dict(source=key,changed=lesson!=notes[prev],
                                 **usage([session.calls[version]]))
    total = usage(session.calls.values())
    report = dict(trials=results,learning=learning,requests=len(session.calls),
                  reads=sum(x["reads"] for x in results.values()),**total)
    session.finish(report)
    return report


if __name__=="__main__":
    check(sys.argv[1:] in ([],["--live"]),"expected --live or offline replay")
    print(json.dumps(experiment(Session("--live" in sys.argv)),indent=2))
