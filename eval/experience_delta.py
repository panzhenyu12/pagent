"""Append-only revision of conditional methods from labeled observations."""
from dataclasses import asdict, dataclass


@dataclass(frozen=True)
class Rule:
    when: str
    accept: tuple[str,...]
    reject: tuple[str,...]
    example: str
    source: str

    def judge(self,observation):
        if observation in self.accept:
            return True
        if observation in self.reject:
            return False
        return None  # No extrapolation from an unseen outcome.

    def text(self):
        return (self.when+"时，仅在已核实范围内接受"+"、".join(self.accept)+
                "。反例为"+self.example+"。")


@dataclass(frozen=True)
class Revision:
    rules: tuple[Rule,...] = ()

    def judge(self,when,observation):
        for rule in self.rules:
            if rule.when==when:
                return rule.judge(observation)
        return None

    def render(self):
        return "".join(rule.text() for rule in self.rules)

    def snapshot(self):
        return [asdict(r) for r in self.rules]

    def revise(self,proposals,witnesses,source):
        """Never modify a parent. The verifier supplies the outcomes independently."""
        rules = list(self.rules)
        audit = []
        if not isinstance(proposals,list):
            return self,["invalid"]
        for item in proposals:
            if not isinstance(item,dict) or set(item)!={"when","accept","counter"}:
                audit.append("invalid")
                continue
            when,yes,no = item["when"],item["accept"],item["counter"]
            if not isinstance(when,str) or when not in witnesses:
                audit.append("unsupported")
                continue
            if not isinstance(yes,list) or not all(isinstance(v,str) for v in yes) or not isinstance(no,str):
                audit.append("invalid")
                continue
            truth = witnesses[when]
            positive = tuple(v for v,ok in truth.items() if ok)
            negative = tuple(v for v,ok in truth.items() if not ok)
            if not positive or not negative or sorted(yes)!=sorted(positive) or no not in negative:
                audit.append("failed_verification")
                continue
            old = next((r for r in rules if r.when==when),None)
            if old is not None:
                audit.append("duplicate" if all(old.judge(v) is ok for v,ok in truth.items()) else "conflict")
                continue
            rules.append(Rule(when,positive,negative,no,source))
            audit.append("added")
        return Revision(tuple(rules)),audit
