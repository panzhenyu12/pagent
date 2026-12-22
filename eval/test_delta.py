"""Offline checks on append-only revision and evaluator isolation."""
from dataclasses import replace
import unittest

from run_delta import BASE, Incremental, Revision, mentor, retained, replay_examples, run, witnesses
from run_series import load, retrieve


def candidate(labels):
    return [dict(when=k,accept=[x for x,b in values.items() if b],
                 counter=next(x for x,b in values.items() if not b)) for k,values in labels.items()]


class DeltaTests(unittest.TestCase):
    def setUp(self):
        self.a,self.b,self.c = load(BASE/"deck.json")
        self.first = witnesses(self.a)
        self.old,_ = Revision().revise(candidate(self.first),self.first,"v1")

    def test_retains_a_without_seeing_c(self):
        second = witnesses(self.b)
        new,log = self.old.revise(candidate(second),second,"v2")
        self.assertEqual(log,["duplicate"]*3+["added"])
        self.assertEqual(retained(self.old,new,{"v1":self.first}),10)
        self.assertTrue(new.render().startswith(self.old.render()))
        self.assertEqual(replay_examples(new,self.a),"YNNYN")
        self.assertEqual(replay_examples(new,self.b),"NYNYN")
        self.assertIsNone(self.old.judge("精确相等","完全相同"))
        self.assertIsNone(new.judge("精确相等","未观察"))
        self.assertFalse(new.judge("精确相等","仅前缀"))
        self.assertEqual(len(self.old.rules),3)
        with self.assertRaises(ValueError):
            retained(self.old,replace(new,rules=new.rules[1:]),{})

    def test_extra_counterexample_preserves_original_scope(self):
        labels = {"精确相等":{"相同":True,"不同":False}}
        old,_ = Revision().revise(candidate(labels),labels,"a")
        extra = {"精确相等":dict(labels["精确相等"],前缀=False)}
        new,log = old.revise(candidate(extra),extra,"b")
        self.assertEqual(log,["extended"])
        self.assertEqual(new.rules[:1],old.rules)
        self.assertTrue(new.render().startswith(old.render()))
        self.assertIn("前缀",new.render())
        self.assertFalse(new.judge("精确相等","前缀"))
        self.assertIsNone(old.judge("精确相等","前缀"))
        self.assertEqual(new.revise(candidate(extra),extra,"c"),(new,["duplicate"]))
        opposite = {"精确相等":{"前缀":True,"不同":False}}
        self.assertEqual(new.revise(candidate(opposite),opposite,"d"),(new,["conflict"]))

    def test_refuse_overwrite_and_incorrect_evidence(self):
        update = {"异常预期":{"正常":True,"本类":False}}
        new,log = self.old.revise(candidate(update),update,"v2")
        self.assertEqual(log,["conflict"])
        self.assertEqual(new,self.old)
        bad = [dict(when="异常预期",accept=["本类"],counter="正常"),
               dict(when="异常预期",accept=["本类","子类"],counter="子类"),
               dict(when="未来条件",accept=[],counter="猜测"),{"replace":"all"}]
        new,log = self.old.revise(bad,self.first,"v2")
        self.assertEqual(log,["failed_verification","failed_verification","unsupported","invalid"])
        self.assertEqual(self.old,new)
        self.assertEqual(self.old.revise(None,self.first,"v2"),(self.old,["invalid"]))

    def test_heldout_not_in_mentor(self):
        question = mentor(self.b,dict(pages=[]),"reply",dict(checks={}),self.old)
        self.assertNotIn(self.c["claim"],question)
        self.assertNotIn(self.c["truth"]["probes"],question)
        task = self.c
        self.assertEqual(task["truth"]["probes"],"YNNNYN")
        trace = retrieve(task,'["1","3","5","6"]',6)
        text = '{"red":["W"],"green":"B","probes":"YNNNYN","scope":false,"cite":[1,3,5,6]}'
        self.assertTrue(Incremental.grade(task,trace,text)["passed"])
        self.assertFalse(Incremental.grade(task,trace,text.replace("YNNNYN","YNNNNN"))["passed"])

    def test_saved_run(self):
        report = run()
        v1,v2 = (report["learning"][k] for k in ("v1","v2"))
        self.assertEqual(v2["rules"][:len(v1["rules"])],v1["rules"])
        self.assertTrue(v2["note"].startswith(v1["note"]))
        self.assertEqual(v2["replayed"],6)
        self.assertEqual(v2["replay_a"],self.a["truth"]["probes"])
        self.assertEqual(report["requests"],14)
        self.assertEqual(report["prior"]["requests"],0)
        self.assertEqual(report["reads"],sum(t["reads"] for t in report["trials"].values()))
        costs = [t["tokens"] for group in ("learning","trials") for t in report[group].values()]
        self.assertEqual(sum(costs),report["tokens"])
        self.assertLessEqual(report["tokens"],load(BASE/"panel.json")["token_limit"])


if __name__=="__main__":
    unittest.main()
