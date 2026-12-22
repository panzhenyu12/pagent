"""Offline invariants and replay for the evidence application series."""
import copy
import unittest

from run_apply import BASE, Revision, compact, experiment, load, prompt, retrieve, run, score
from run_series import usage
from apply_complete import project, run as full_replay


class ApplyTests(unittest.TestCase):
    def setUp(self):
        self.deck = load(BASE/"deck.json")
        self.c = self.deck[-1]
        self.trace = retrieve(self.c,compact(self.c["needed"]),6)
        self.good = dict(red="J",green="F",scope=False,versions=["3","6"],rows=[
            dict(e=["57","1","4"],r="---",check=bits,result=out)
            for bits,out in zip(("YYY","NYY","YNN","YYN","YYY","NYY"),"YNNNYN",strict=True)])

    def test_independent_failures(self):
        def assess(x):
            return score(self.c,Revision(),self.trace,compact(x))
        self.assertTrue(assess(self.good)["passed"])
        for field,value,test in [("e",["7","1","4"],"cited"),("r","A--","matched"),
                                 ("check","YYN","conditions"),("result","N","consistent")]:
            bad = copy.deepcopy(self.good)
            bad["rows"][0][field] = value
            self.assertFalse(assess(bad)["checks"][test])
            self.assertFalse(assess(bad)["passed"])
        self.assertFalse(assess(dict(self.good,versions=["6"]))["passed"])

    def test_no_unsupported_citation(self):
        trace = retrieve(self.c,'["1","3","4","6","7"]',6)
        self.assertFalse(score(self.c,Revision(),trace,compact(self.good))["rows"][0]["cited"])
        self.assertFalse(score(self.c,Revision(),trace,"bad JSON")["passed"])

    def test_prompt_blind(self):
        masked = dict(self.c,truth={},conditions=[],needed=[],sources=[],checks=[],pages={})
        for detailed in (True,False):
            self.assertEqual(prompt(masked,Revision(),self.trace,detailed),
                             prompt(self.c,Revision(),self.trace,detailed))

    def test_pairing_and_no_leakage(self):
        class Stub:
            cfg = load(BASE/"panel.json")
            ledger = None
            opts = load(BASE/"config.json")
            calls = {}
            prompts = {}

            def batch(self,jobs,**kwargs):
                result = {}
                for key,text,mentor in jobs:
                    result[key] = '["1"]' if key.endswith("-read") else "[]" if mentor else compact(dict(tag=key))
                    self.prompts[key] = text
                    self.calls[key] = dict(Stop="end_turn",Usage={"output":5})
                return result

            def finish(self,report):
                pass

        stub = Stub()
        stub.deck = self.deck
        report = experiment(stub)
        self.assertEqual(report["requests"],17)
        self.assertEqual(report["reads"],6)
        self.assertIn("B-v1-answer",stub.prompts["v2"])
        self.assertNotIn("B-none-answer",stub.prompts["v2"])
        self.assertNotIn(self.c["claim"],stub.prompts["v2"])
        self.assertEqual(stub.prompts["C-v2-answer"],stub.prompts["detail-low"])
        self.assertEqual(stub.prompts["brief-high"],stub.prompts["brief-low"])
        self.assertEqual(usage(stub.calls.values())["tokens"],85)

    def test_projection_cannot_supply_missing_positive_or_repair_counterexample(self):
        table = {"kind":{"right":True,"other":False,"wrong":False}}
        proposal = [dict(when="kind",accept=["right","wrong"],counter="other")]
        clean = project(proposal,table)
        self.assertEqual(clean[0]["accept"],["right"])
        self.assertEqual(proposal[0]["accept"],["right","wrong"])
        for broken in (dict(proposal[0],accept=["wrong"]),dict(proposal[0],counter="right"),
                       dict(proposal[0],accept=["right","unverified"])):
            rev,_ = Revision().revise(project([broken],table),table,"A")
            self.assertFalse(rev.rules)

    def test_control_caps_and_full_replay(self):
        saved = load(BASE/"receipts.json")
        self.assertEqual(saved["calls"]["C-none-read"]["digest"],saved["calls"]["C-v1-read"]["digest"])
        for a,b in (("brief-low","brief-high"),("detail-low","C-v2-answer")):
            self.assertEqual(saved["calls"][a]["digest"],saved["calls"][b]["digest"])
            self.assertLess(saved["report"]["controls"][a]["cap"],saved["report"]["controls"][b]["cap"])
        full = full_replay()
        self.assertEqual(full["reads"],len(self.c["index"]))
        self.assertEqual(full["requests"],3)
        self.assertEqual(full["including_main"],full["tokens"]+saved["report"]["tokens"])
        self.assertLessEqual(full["including_main"],load(BASE/"panel.json")["token_limit"])
        self.assertEqual([len(t["rules"]) for t in full["trials"].values()],[0,1,2])

    def test_same_prompt_high_reading_receipt(self):
        from read_check import run
        report = run()
        self.assertEqual(report["high"]["conditions"],18)
        self.assertEqual(report["high"]["hits"],6)
        self.assertTrue(report["high"]["over_budget"])
        self.assertTrue(report["high"]["over_output"])
        self.assertFalse(report["high"]["passed"])

    def test_replay_budget(self):
        report = run()
        self.assertEqual(report["requests"],17)
        self.assertLessEqual(report["tokens"],load(BASE/"panel.json")["token_limit"])
        tasks = [*report["trials"].values(),*report["learning"].values()]
        extras = [v for k,v in report["controls"].items() if k!="C-v2-answer"]
        self.assertEqual(report["tokens"],sum(r["tokens"] for r in tasks+extras))
        self.assertEqual(report["reads"],sum(r["reads"] for r in report["trials"].values()))


if __name__=="__main__":
    unittest.main()
