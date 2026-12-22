"""Protocol tests without model access or execution of generated code."""
import json
import unittest
from unittest.mock import patch as mock

from repair_agent import CONTROL, validate
from repair_stats import summarize
from repair_check import evidence, sources, verify
from repair_grade import BASE, patch
from repair_loop import experiment, revise
from series_cases import load


class FakeSession:
    def __init__(self):
        self.calls = {}
        self.requests = []
        self.deck = dict(train=["alpha", "beta"], audit=["gamma", "delta"])
        self.opts = dict(rounds=2, thinking="high", mentor_thinking="high")
        self.cfg = dict(notes=4)

    def batch(self, jobs):
        (key, text, mentor), = jobs
        self.requests.append((key, text, mentor))
        self.calls[key] = dict(Stop="end_turn", Usage={"output": 1})
        answer = dict(line=2, code="return x", used=1)
        if mentor:
            answer = dict(fix=answer, slot=1, note="首条方法" if "alpha" in key else "修订方法")
        return {key: json.dumps(answer)}

    def finish(self, report):
        pass


class RepairTests(unittest.TestCase):
    def test_archived_tool_availability_and_metrics(self):
        trial = load(BASE/"agent.json")
        validate(trial)
        control = load(BASE/"control.json")
        validate(control, CONTROL)
        for key in ("options", "solution", "harness"):
            self.assertEqual(control[key], trial[key])
        self.assertEqual(trial["experience"], [])
        self.assertEqual(len(control["experience"]), 1)
        trial["activity"][0]["available"].remove("save_experience")
        with self.assertRaisesRegex(ValueError, "tool or thinking drift"):
            validate(trial)
        stats = summarize(load(BASE/"receipts.json"))
        after = load(BASE/"check.json")["report"]
        self.assertEqual(after["combined_tokens"], stats["tokens"]+after["tokens"])
        self.assertLessEqual(after["combined_tokens"], load(BASE/"panel.json")["token_limit"])

    def test_single_line(self):
        src = 'def foo(x):\n    return x + 1\n"""description"""'
        self.assertEqual(patch(src, dict(line=2, code=" return x ")),
                         'def foo(x):\n    return x\n"""description"""')
        for pos, code in [(1, "pass"), (3, "pass"), (True, "pass"), (2, "open('x')"),
                          (2, "return x + 1"), (2, "pass\npass"), (2, "return (")]:
            self.assertIsNone(patch(src, dict(line=pos, code=code)))

    def test_failed_repair_does_not_teach(self):
        old = {1: "旧方法"}
        for passed, slot, note in [(False, 1, "新方法"), (True, 3, "跳号"),
                                   (True, 1, "alpha"), (True, 1, " "), (True, True, "非法")]:
            self.assertEqual(revise(old, dict(slot=slot, note=note), passed, ["alpha"], 2), old)
        self.assertEqual(revise(old, dict(slot=2, note="补充"), True, [], 2),
                         {1: "旧方法", 2: "补充"})
        self.assertEqual(old, {1: "旧方法"})

    def test_retry_freeze_and_blinding(self):
        s = FakeSession()
        scores = [dict(passed=False)] + [dict(passed=True)]*6
        with mock("repair_loop.task", return_value=("src", [], "gold")), \
             mock("repair_loop.controls", return_value=dict(example="counterexample")), \
             mock("repair_loop.assess", side_effect=scores):
            report = experiment(s)
        self.assertTrue(report["rounds"][0]["retry"]["passed"])
        self.assertNotIn("retry", report["rounds"][1])
        self.assertEqual(report["rounds"][0]["notes"], {1: "首条方法"})
        self.assertEqual([r[0] for r in s.requests[4:]],
                         ["none-gamma", "learned-gamma", "learned-delta", "none-delta"])
        for key, text, mentor in s.requests:
            self.assertNotIn("gold", text)
            self.assertEqual("counterexample" in text, mentor)
            if not mentor:
                self.assertEqual("修订方法" in text, key.startswith("learned-"))
                self.assertEqual("首条方法" in text, key == "learn-beta")

    def test_note_check_sees_no_answer_and_keeps_lineage(self):
        rows = [dict(passed=True, name="alpha", notes={"1": "a"}),
                dict(passed=True, name="beta", notes={"1": "b", "2": "c"})]
        self.assertEqual(sources(rows), {"1": ["alpha", "beta"], "2": ["beta"]})
        data = ('src"""contract Example: secret"""', [([1], "secret")], "gold")
        with mock("repair_check.task", return_value=data):
            text, answers = evidence("a", ["alpha"])
        self.assertNotIn("secret", text)
        self.assertNotIn("gold", text)
        reply = dict(id=1, expected="secret", reason="why", note="changed")
        self.assertEqual(verify(reply, answers, "a", []), "prediction_verified")
        for change in (dict(id=2), dict(expected=False)):
            self.assertEqual(verify({**reply, **change}, answers, "a", []), "prediction_failed")

    def test_fail_before_calls(self):
        for field in ("thinking", "mentor_thinking"):
            s = FakeSession()
            s.opts[field] = "off"
            with self.assertRaisesRegex(ValueError, "high"):
                experiment(s)
            self.assertFalse(s.calls)
        s = FakeSession()
        s.deck["audit"].append("alpha")
        with self.assertRaisesRegex(ValueError, "overlapping"):
            experiment(s)

    def test_budget_for_planned_requests(self):
        deck, panel, cfg = (load(BASE/(file+".json")) for file in ("deck", "panel", "config"))
        self.assertEqual(cfg["rounds"], len(deck["train"]))
        self.assertEqual(panel["request_limit"], 2*(len(deck["train"])+len(deck["audit"])))
