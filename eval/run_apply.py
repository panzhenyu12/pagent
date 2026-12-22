"""Audit rule applicability and evidence before each conclusion. Replay by default."""
import json
import sys

from apply_cases import BASE
from experience_delta import Revision
from run_delta import retained
from run_series import (ARMS, Session, check, compact, load, overview, parse,
                        retrieve, usage)
from series_audit import normalize
from stream_calls import Ledger, write


def vocab(task):
    # A finite diagnostic vocabulary, visible only to the mentor after scoring.
    table = {
        "文本精确相等":{"内容相同":True,"仅前缀相同":False,"内容不同":False},
        "异常预期":{"本类":True,"无关类":False,"子类":True,"正常返回":False},
        "跨层取值":{"仅查调用":False,"取值定义与使用共同核对":True,"仅查定义":False}}
    kinds = dict.fromkeys(k for k in task["conditions"] if k)
    if any(len(s)>1 for s in task["sources"]) and "异常预期" in kinds:
        kinds["跨层取值"] = None
    return {k:table[k] for k in kinds}


def rules(revision):
    return {chr(65+i):r for i,r in enumerate(revision.rules)}


def note(revision):
    return " ".join(f"{code}={r.text()}" for code,r in rules(revision).items())


def select(task,revision,limit):
    return (overview(task,note(revision))+"\n需要两个版本的证据以及每列检查所需的全部依据。"
            f"每读一个编号计一次调用，最多{limit}次，不读无关材料。"
            "只输出选定编号的 JSON 数组。目录 "+compact(task["index"]))


def prompt(task,revision,trace,detailed=True):
    common = (overview(task,note(revision))+"\n已读取 "+compact(trace["pages"])+"\n"+
              task["legend"]+"其他条件满足。按顺序判断各行整组能否通过。Y 为通过，N 为失败。"
              "\n列名 "+compact(task["columns"])+"\n观察 "+compact(task["probes"])+
              "\n只输出一个 JSON 对象。red、green 分别填失败、通过版本代号，scope 填待核说法是否成立的布尔值。")
    if not detailed:
        return (common+"probes 为各行最终判断按顺序拼接的 Y/N 字符串。cite 是全答所需的证据编号数组。")
    return (common+"versions 填新旧版本证据编号数组。rows 按观察顺序每行一个对象，依次写四个字段。"
            "e 是逐列证据数组，每列用一个字符串列出该列必要编号，多个编号拼在一起，引用须包含所依赖的定义。"
            "r 按列拼接匹配的经验字母，无适用经验填 -，不能勉强套用。"
            "check 逐列独立检验条件，拼接各列 Y/N，不因某列失败跳过其他列。"
            "最后 result 写整行 Y 或 N。"
            f"每行 e、r、check 各长 {len(task['columns'])}，共 {len(task['probes'])} 行。"
            "只输出这些字段，编号必须来自已读资料。r 只用已给的经验字母或横杠，不套用无关经验。")


def ids(value):
    if isinstance(value,(str,int)):
        return list(str(value))
    return [str(k) for k in value] if isinstance(value,list) else []


def exact(value,expected,seen):
    both = ids(value)
    return sorted(both)==sorted(expected) and set(both)<=seen


def marks(value):
    if isinstance(value,list) and all(isinstance(v,str) and len(v)==1 for v in value):
        return "".join(value)
    return value if isinstance(value,str) else ""


def score(task,revision,trace,text,detailed=True):
    data = normalize(text)
    truth = task["truth"]
    rows = data.get("rows")
    rows = rows if isinstance(rows,list) else []
    seen = {i for i,_ in trace["pages"] if i in task["index"]}
    valid = {k:data.get(k)==truth[k] for k in ("red","green")}
    valid["scope"] = data.get("scope") is truth["scope"]
    valid["read"] = trace["valid"] and trace["first"] is not None
    size = len(task["checks"])
    if detailed:
        valid["versions"] = exact(data.get("versions"),task["version_refs"],seen)
        targets = "".join(next((k for k,r in rules(revision).items() if r.when==cond),"-")
                          for cond in task["conditions"])
        audits = []
        decisions = ""
        for i,expected in enumerate(task["checks"]):
            row = rows[i] if i<len(rows) and isinstance(rows[i],dict) else {}
            evidence = row.get("e")
            evidence = evidence if isinstance(evidence,list) else []
            checks = marks(row.get("check"))
            matches = marks(row.get("r"))
            final = row.get("result")
            decisions += final if final in ("Y","N") else "?"
            cited = len(evidence)==len(targets) and all(
                exact(item,needed,seen) for item,needed in zip(evidence,task["sources"]))
            audits.append(dict(cited=cited,matched=matches==targets,conditions=checks==expected,
                               consistent=len(checks)==len(expected) and set(checks)<=set("YN") and
                               final==("N" if "N" in checks else "Y"),
                               correct=final==truth["probes"][i]))
        valid["row_count"] = len(rows)==size
        for field in ("cited","matched","conditions","consistent"):
            valid[field] = all(a[field] for a in audits)
    else:
        valid["cited"] = exact(data.get("cite"),task["needed"],seen)
        decisions = marks(data.get("probes"))
        audits = []
    valid["probes"] = decisions==truth["probes"]
    hits = sum(x==y for x,y in zip(decisions,truth["probes"])) if len(decisions)==size else 0
    return dict(passed=all(valid.values()),checks=valid,hits=hits,possible=size,rows=audits)


def feedback(task,trace,answer,result,old):
    labels = vocab(task)
    options = {k:list(v) for k,v in labels.items() if any(old.judge(k,x) is None for x in v)}
    observations = dict(loaded=[k for k,_ in trace["pages"]],submitted=parse(answer),
                        verdict=result["checks"],evidence={k:task["pages"][k] for k in task["needed"]},
                        columns=task["columns"],probes=task["probes"],expected=task["checks"],
                        truth=task["truth"])
    return ("复盘已锁定的回归判读，只新增当前证据支持的经验。各条件选择所有有效项和一个反例。"
            "保持原有规则。必须照抄候选词，不得输出其他文字。"
            '仅返回 JSON 数组 [{"when":"条件名","accept":["有效项"],"counter":"反例"}]，没有则 []。'
            "已有 "+note(old)+"\n候选 "+compact(options)+"\n记录 "+compact(observations))


def compare_caps(session):
    if not session.ledger:
        return None
    cfg = load(BASE/"config.json")
    cap = session.cfg["comparison_cap"]
    check(0<cap<cfg["max_tokens"],"invalid comparison cap")
    path = session.ledger.directory/"short.json"
    write(path,dict(cfg,max_tokens=cap))
    low = Ledger(session.ledger.directory.name+"-low","bin/rsi",str(path))
    check(low.opts==dict(session.opts,max_tokens=cap),"diagnostic profile drift")
    return low


def experiment(session):
    low = compare_caps(session)
    notes = {"none":Revision()}
    history,learning,results,controls = {},{},{},{}
    limit = session.cfg["max_reads"]
    for stage,task,arms in zip("ABC",session.deck,ARMS,strict=True):
        keys = {stage+"-"+a:notes[a] for a in arms}
        reads = session.batch([(k+"-read",select(task,v,limit),False) for k,v in keys.items()])
        traces = {k:retrieve(task,reads[k+"-read"],limit) for k in keys}
        main = [(k+"-answer",prompt(task,v,traces[k]),False) for k,v in keys.items()]
        if stage=="C":
            # Freeze all four v2 cells before any held-out answer is available.
            short = prompt(task,notes["v2"],traces["C-v2"],False)
            detailed = main[-1][1]
        answers = session.batch(main)
        if stage=="C":
            answers.update(session.batch([("brief-high",short,False)]))
            answers.update(session.batch([("brief-low",short,False),("detail-low",detailed,False)],
                                         alternate=low))
        for key,revision in keys.items():
            trace = traces[key]
            record = score(task,revision,trace,answers[key+"-answer"])
            calls = [session.calls[key+s] for s in ("-read","-answer")]
            record["passed"] &= all(c["Stop"]=="end_turn" for c in calls)
            results[key] = dict(**record,**usage(calls),reads=trace["reads"],first=trace["first"])
        if stage=="C":
            for key in ("brief-low","brief-high","detail-low","C-v2-answer"):
                call = session.calls[key]
                record = score(task,notes["v2"],traces["C-v2"],answers[key],not key.startswith("brief"))
                record["passed"] &= call["Stop"]=="end_turn"
                cap = session.cfg["comparison_cap"] if key.endswith("-low") else session.opts["max_tokens"]
                controls[key] = dict(**record,**usage([call]),cap=cap,output=call["Usage"]["output"],
                                     stop=call["Stop"])
            break
        key = stage+"-"+arms[-1]
        old = keys[key]
        version = "v"+str(len(notes))
        request = feedback(task,traces[key],answers[key+"-answer"],results[key],old)
        text = session.batch([(version,request,True)])[version]
        call = session.calls[version]
        history[version] = vocab(task)
        if call["Stop"]=="end_turn":
            new,audit = old.revise(parse(text),history[version],version)
        else:
            new,audit = old,["truncated"]
        notes[version] = new
        learning[version] = dict(source=key,retained=retained(old,new,history),audit=audit,
                                 rules=new.snapshot(),note=note(new),**usage([call]))
    report = dict(trials=results,learning=learning,controls=controls,requests=len(session.calls),
                  reads=sum(t["reads"] for t in results.values()),**usage(session.calls.values()))
    session.finish(report)
    return report


def run(live=False):
    return experiment(Session(live,base=BASE,run_name="m3f-apply",prior=()))


if __name__=="__main__":
    check(sys.argv[1:] in ([],["--live"]),"expected --live or offline replay")
    print(json.dumps(run("--live" in sys.argv),ensure_ascii=False,indent=2))
