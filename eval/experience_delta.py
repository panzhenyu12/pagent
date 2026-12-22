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
        if not self.accept:
            return self.when+"时，补充反例为"+"、".join(self.reject)+"。"
        return (self.when+"时，仅在已核实范围内接受"+"、".join(self.accept)+
                "。反例为"+self.example+"。")


@dataclass(frozen=True)
class Revision:
    rules: tuple[Rule,...] = ()

    def judge(self,when,observation):
        for rule in self.rules:
            if rule.when==when and (result:=rule.judge(observation)) is not None:
                return result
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
            current = Revision(tuple(rules))
            known = {v:current.judge(when,v) for v in truth}
            if any(old is not None and old is not truth[v] for v,old in known.items()):
                audit.append("conflict")
                continue
            added_yes = tuple(v for v in positive if known[v] is None)
            added_no = tuple(v for v in negative if known[v] is None)
            if not added_yes and not added_no:
                audit.append("duplicate")
                continue
            # An existing scope can gain new observations without replacing
            # its original examples, source, or rendering.
            extending = any(r.when==when for r in rules)
            rules.append(Rule(when,added_yes,added_no,no,source))
            audit.append("extended" if extending else "added")
        return Revision(tuple(rules)),audit
