"""Offline tests for the A/B/C protocol; no providers or upstream checkouts."""
import copy
import json
import unittest

from run_series import (ARMS, DECK, PANEL, Session, answer, choose, experiment, grade, load,
                        require_thinking, retrieve, usage)
from series_audit import audit, normalize
from series_cases import passed


class ProtocolTests(unittest.TestCase):
    def setUp(self):
        self.deck = load(DECK)

    def test_series_requires_thinking_for_both_roles(self):
        for path in PANEL.parent.parent.glob("m3f*/config.json"):
            opts = load(path)
            self.assertEqual((opts["thinking"],opts["mentor_thinking"]),("high","high"))
            require_thinking(opts)
            for field in ("thinking","mentor_thinking"):
                for value in ("off","auto",""):
                    with self.assertRaises(ValueError):
                        require_thinking(dict(opts,**{field:value}))

    def test_excess_output_stops_serial_dispatch(self):
        from types import SimpleNamespace
        from stream_calls import digest
        session = Session(False)
        opts = load(PANEL.parent/"config.json")
        calls = []
        def overrun(group):
            calls.append(group)
            return [dict(ID="first",digest=digest("Falsex"),Failed=False,
                         Usage={"output":opts["max_tokens"]+1})]
        session.ledger = SimpleNamespace(opts=opts,batch=overrun)
        session.opts = opts
        session.spent = 0
        with self.assertRaisesRegex(ValueError,"reported output"):
            session.batch([("first","x",False),("second","y",False)])
        self.assertEqual(calls,[[("first","x",False)]])

    def test_oracles_and_subtype(self):
        self.assertEqual([r["truth"]["probes"] for r in self.deck],["YNNY","NYNY","NNYNY"])
        self.assertTrue(passed([("IOException",True)],["eof+"]))
        self.assertFalse(passed([("IOException",True)],["eof-"]))
        self.assertFalse(passed([("ZipException",False)],["io+"]))
        self.assertTrue(passed([("ZipException",False)],["zip-"]))

    def test_heldout_labels_invisible(self):
        task = self.deck[-1]
        changed = copy.deepcopy(task)
        changed.update(truth={},needed=[],pages={})
        self.assertEqual(choose(task,"",5),choose(changed,"",5))
        self.assertEqual(answer(task,"",[]),answer(changed,"",[]))

    def test_evidence_and_scope_are_both_required(self):
        task = self.deck[1]
        needed = task["needed"]
        ok = dict(task["truth"],cite=needed)
        trace = retrieve(task,json.dumps([needed[0]]+needed),5)
        self.assertEqual((trace["reads"],trace["repeats"],trace["first"]),(5,1,5))
        self.assertTrue(grade(task,trace,json.dumps(ok))["passed"])
        for wrong in [dict(ok,cite=needed[:-1]),dict(ok,scope=1),dict(ok,probes="YYYY")]:
            self.assertFalse(grade(task,trace,json.dumps(wrong))["passed"])
        for req in [needed[:-1],needed+["bogus"],needed*2,[],None]:
            trace = retrieve(task,json.dumps(req),5)
            self.assertLessEqual(trace["reads"],5)
            self.assertFalse(grade(task,trace,json.dumps(ok))["passed"])

    def test_causal_blinding(self):
        prompts = {}

        class Stub:
            cfg = load(PANEL)
            calls = {}

            def batch(self,jobs):
                result = {}
                for key,text,mentor in jobs:
                    prompts[key] = text
                    result[key] = ({"v1":"initial lesson","v2":"revised lesson"}[key] if mentor else '["1"]'
                                   if key.endswith("-read") else "reply-"+key)
                    self.calls[key] = {"Stop":"end_turn","Usage":{"output":10,"reasoning":8}}
                return result

            def finish(self,report):
                self.report = report

        trial = Stub()
        report = experiment(trial)
        self.assertEqual(report["tokens"],140)
        self.assertEqual(report["requests"],14)
        self.assertIn("reply-A-none-answer",prompts["v1"])
        self.assertIn("reply-B-v1-answer",prompts["v2"])
        self.assertNotIn("reply-B-none-answer",prompts["v2"])
        for stage,arms in zip("ABC",ARMS,strict=True):
            for arm in arms:
                for suffix in ("read","answer"):
                    prompt = prompts[f"{stage}-{arm}-{suffix}"]
                    self.assertNotIn("reply-",prompt)
                    for v in ("v1","v2"):
                        self.assertEqual({"v1":"initial lesson","v2":"revised lesson"}[v] in prompt,arm==v)

    def test_normalization_never_guesses(self):
        data = normalize('{"red":[],"green":["a","b"],"probes":["Y","N"]}')
        self.assertEqual(data,dict(red=[],green=["a","b"],probes="YN"))
        self.assertEqual(normalize('{"red":["X"]}'),dict(red="X"))
        rows = audit()
        self.assertEqual([rows["C-"+a]["hits"] for a in ARMS[-1]],[2,3,2])
        self.assertFalse(any(t["normalized_pass"] for t in rows.values()))

    def test_replay_and_full_cost(self):
        session = Session(False)
        results = experiment(session)
        rows = [*results["trials"].values(),*results["learning"].values()]
        self.assertEqual(results["tokens"],sum(r["tokens"] for r in rows))
        self.assertEqual(results["tokens"],usage(session.calls.values())["tokens"])
        self.assertLessEqual(results["combined_tokens"],session.cfg["token_limit"])
        self.assertEqual(results["combined_tokens"],results["prior"]["tokens"]+results["tokens"])
        self.assertEqual(results["prior"]["reads"],4)
        self.assertTrue(all(not r["ID"].startswith("C-") for r in session.prior))


if __name__=="__main__":
    unittest.main()
