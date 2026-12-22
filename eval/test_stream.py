import contextlib
import copy
import io
import json
import tempfile
import unittest
from pathlib import Path

from build_stream import DIR, digest, load, validate
from stream_impact import check, question
from evolve_stream import compare, decision, grade, run
from replay_stream import validate as validate_results


def answer(text, stop="end_turn", output=2):
    return {"Text": text, "Stop": stop, "Usage": {"uncached_input": 10, "output": output}}


class FakeLedger:
    def __init__(self, directory, promote):
        self.offline = False
        self.directory = directory
        self.calls = {}
        self.opts = dict(k=1, rounds=20, limit=100000, task_budget=500)
        _, self.panels = load()
        self.promote = promote

    def batch(self, tasks):
        result = []
        for key, text, mentor in tasks:
            fields = key.split("-")
            if key.startswith("audit"):
                if not (self.directory/"frozen.json").exists():
                    raise AssertionError("early audit")
            elif any(row["test"][0] in text for s in ("audit-a", "audit-b") for row in self.panels[s]):
                raise AssertionError("leaked transfer panel")
            if mentor:
                result_text = "Recheck "+key
            elif self.promote and key.startswith("r") and fields[-1] == "right":
                result_text = self.panels["train"][int(fields[0][1:])*4+int(fields[1])]["truth"]
            else:
                result_text = "ABCDEF"
            self.calls[key] = answer(result_text)
            result.append(self.calls[key])
        return result


class StreamTests(unittest.TestCase):
    def test_published_snapshots_and_patches(self):
        report = json.loads((DIR/"results.json").read_text())
        validate_results(report)
        accepted = json.loads((DIR/"accepted.json").read_text())
        self.assertEqual([(s["round"],s["new"]) for s in report["rounds"] if s["passed"]],
                         [(r["round"],digest(r["procedure"])) for r in accepted])
        check(json.loads((DIR/"impact-results.json").read_text()), report)
        rows = json.loads((DIR/"impact.json").read_text())
        self.assertEqual(len(set(question(row) for row in rows)), 10)

    def test_nonformat_errors_only(self):
        row = {"truth": "AD"}
        self.assertTrue(grade(row, answer("d,a"))["content"])
        self.assertFalse(grade(row, answer("d,a"))["strict"])
        self.assertFalse(grade(row, answer("AD", "max_tokens"))["content"])
        rows = [row]*4
        before = [answer("d,a"), answer("B"), answer(""), answer("AD")]
        after = [answer("AD")]*3+[answer("A")]
        result = compare(rows, before, after)
        self.assertEqual((result["errors"], result["fixed"], result["hurt"]), (1,1,1))

    def test_veto_cost_regression_and_format_only(self):
        rows = [{"truth":"AD"}]*3
        draft = [answer("B")]*3
        good, bad = answer("AD"), answer("B")
        for control, proposal in [([good,bad,bad], [bad,good,good]),
                                  ([bad]*3, [answer("AD", output=11)]*3),
                                  ([answer("d,a")]*3, [good]*3)]:
            self.assertFalse(decision(rows, draft, control, proposal, True)["passed"])
        self.assertTrue(decision(rows, draft, [bad]*3, [good]*3, True)["passed"])

    def test_reject_overlap(self):
        src, panels = load()
        panels["audit-a"][0] = panels["train"][0]
        with self.assertRaises(ValueError):
            validate(src, panels)

    def test_lineage_billing_and_frozen_audits(self):
        for promote, count in [(False,344), (True,384)]:
            with tempfile.TemporaryDirectory() as root, contextlib.redirect_stdout(io.StringIO()):
                data = run(FakeLedger(Path(root), promote))
                validate_results(data)
                self.assertEqual(data["total"]["calls"], count)
                self.assertFalse(data["stable"])
                for path, value in [(("stable",), True), (("total","tokens"), 0),
                                    (("rounds",4,"old"), "bad"),
                                    (("rounds",1,"passed"), not promote)]:
                    bad = copy.deepcopy(data)
                    p = bad
                    for part in path[:-1]:
                        p = p[part]
                    p[path[-1]] = value
                    with self.assertRaises(ValueError):
                        validate_results(bad)
