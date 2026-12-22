"""Conditional, append-only experience revision. The C trials never teach."""
import json
import sys

from delta_cases import BASE
from experience_delta import Revision
from run_series import Session, check, compact, experiment, grade, overview, parse
from series_audit import normalize


def witnesses(task):
    # Finite, pre-registered rubric. Only categories present in this project
    # can be learned. The mentor sees the vocabulary, not its labels.
    rows = {"版本核对":{"仅凭修订记录":False,"新旧记录齐全":True,"仅凭旧记录":False},
            "整组判定":{"全不满足":False,"部分满足":False,"逐项均满足":True}}
    if "异常预期" in task["kinds"]:
        rows["异常预期"] = {"本类":True,"无关异常":False,"子类":True,"正常":False}
    if "精确相等" in task["kinds"]:
        rows["精确相等"] = {"仅前缀":False,"其他值":False,"完全相同":True,"抛异常":False}
    return rows


def mentor(task,trace,submitted,result,parent):
    verified = witnesses(task)
    options = {k:list(v) for k,v in verified.items() if any(parent.judge(k,x) is None for x in v)}
    feedback = dict(read=trace["pages"],answer=submitted[:420],checks=result["checks"],
                    observations=task["probes"],legend=task["legend"],claim=task["claim"],
                    verified=task["truth"],evidence=[task["pages"][k] for k in task["needed"]])
    return ("复盘已结束的回归审核。根据核验结果归纳可复用的方法。保留已有内容，"
            "仅为候选表中有依据的条件各补一条。accept 列全该条件下足以通过的选项，"
            "counter 选一个最容易误判的反例。严格照抄候选词，不写题号和答案。"
            '只返回 JSON 数组 [{"when":"条件名","accept":["选项"],"counter":"反例选项"}]。'
            "无新增则返回 []。已有方法 "+parent.render()+"\n候选表 "+compact(options)+
            "\n核验记录 "+compact(feedback))


def retained(old,new,history):
    check(new.rules[:len(old.rules)]==old.rules and new.render().startswith(old.render()),"parent changed")
    count = 0
    for rule in old.rules:
        for obs,label in history[rule.source][rule.when].items():
            check(new.judge(rule.when,obs) is label,"previously verified outcome changed")
            count += 1
    return count


def replay_examples(revision,task):
    """Replay learned judgments, abstaining on any uncovered condition."""
    kinds = task["kinds"]
    out = []
    for case in task["probes"]:
        checks = kinds*len(case) if len(kinds)==1 else kinds
        outcomes = [revision.judge(k,v) for k,v in zip(checks,case,strict=True)]
        if None in outcomes:
            out.append("?")
            continue
        combination = ("逐项均满足" if all(outcomes) else
                       "部分满足" if any(outcomes) else "全不满足")
        out.append({True:"Y",False:"N",None:"?"}[revision.judge("整组判定",combination)])
    return "".join(out)


class Incremental:
    def __init__(self,deck):
        self.deck = deck
        self.current = Revision()
        self.history = {}

    @staticmethod
    def answer(task,note,pages):
        return (overview(task,note)+"\n已读编号和内容 "+compact(pages)+"\n"+task["legend"]+
                "其余条件满足。对下列每一行判断整组是否通过。"+compact(task["probes"])+
                "\n返回单个 JSON 对象。red、green 分别填失败、通过的版本代号字符串，"
                f"probes 填按行拼接的{len(task['probes'])}个 Y 或 N，Y 表示通过。"
                "scope 填待核说法是否有证据支持的布尔值，cite 只列必要的已读编号数组。")

    @staticmethod
    def grade(task,trace,text):
        data = normalize(text)
        result = grade(task,trace,compact(data))
        p = data.get("probes")
        truth = task["truth"]["probes"]
        result["hits"] = sum(x==y for x,y in zip(p,truth)) if isinstance(p,str) and len(p)==len(truth) else 0
        result["possible"] = len(truth)
        return result

    def revise(self,session,version,task,trace,submitted,result):
        before = self.current
        job = mentor(task,trace,submitted,result,before)
        text = session.batch([(version,job,True)])[version]
        evidence = witnesses(task)
        if session.calls[version]["Stop"]=="end_turn":
            after,audit = before.revise(parse(text),evidence,version)
        else:
            after,audit = before,["truncated"]
        replayed = retained(before,after,self.history)
        original = self.deck[0]
        prior = replay_examples(before,original)
        current = replay_examples(after,original)
        check(all(p=="?" or p==q for p,q in zip(prior,current,strict=True)),"old case changed")
        check(all(p=="?" or p==q for p,q in zip(current,original["truth"]["probes"],strict=True)),
              "prior case not verified")
        self.history[version] = evidence
        self.current = after
        return after.render(),dict(audit=audit,retained_rules=len(before.rules),
                                   replayed=replayed,replay_a=current,rules=after.snapshot(),note=after.render())


def run(live=False):
    session = Session(live,base=BASE,run_name="m3f-delta",prior=())
    return experiment(session,protocol=Incremental(session.deck))


if __name__=="__main__":
    check(sys.argv[1:] in ([],["--live"]),"expected --live or offline replay")
    print(json.dumps(run("--live" in sys.argv),ensure_ascii=False,indent=2))
