"""Offline regression checks for the single-rule self-review experiment."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_dev_cases import build
from replay_m3b_r08 import ROOT, SAVED, check_review, check_source, coverage, read, verify


class ReviewTests(unittest.TestCase):
    def test_fixtures_and_oracles(self):
        with TemporaryDirectory() as d:
            root = Path(d)
            build(root)
            self.assertEqual(len(list(root.glob("dev-review/*.json"))), 8)
            self.assertEqual(len(list(root.glob("dev-transfer/*.json"))), 4)
            for f in root.rglob("*"):
                if f.is_file():
                    self.assertEqual(f.read_bytes(), (ROOT / f.relative_to(root)).read_bytes(), str(f))

    def test_receipts(self):
        data = read(SAVED)
        check_source(data)
        for group in ("natural", "omission"):
            verify(data[group], group == "omission")
            data[group]["result"]["total"]["tokens"] += 1
            with self.assertRaises(ValueError):
                verify(data[group], group == "omission")

    def test_grade_and_pairing(self):
        data = read(SAVED)
        row = data["natural"]["rows"]["retry-branch"][1]
        row["proof"][0] ^= 1
        with self.assertRaises(ValueError):
            verify(data["natural"])
        row["proof"][0] ^= 1
        row["path"] = row["draft"]
        with self.assertRaises(ValueError):
            verify(data["natural"])
        data["omission"]["rows"]["retry-branch"][0]["draft"][2] += 2
        with self.assertRaises(ValueError):
            check_source(data)

    def test_boundary(self):
        draft = dict(role="assistant", content="draft")
        note = dict(origin="hook", origin_subtype="before_complete", message=dict(role="user", content="check"))
        events = [dict(message=draft), note, dict(step={"step": 2})]
        self.assertEqual(len(check_review(events, [draft], "check")), 2)
        for seq, prefix, hint in [(events, [], "check"), (events, [draft], "different"),
                                  (events + [note], [draft], "check"), (events[:-1], [draft], "check")]:
            with self.assertRaises(ValueError):
                check_review(seq, prefix, hint)

    def test_truncated_evidence(self):
        def result(tool, text):
            return {"message": {"tool_results": [{"tool_name": tool, "content": text}]}}
        warning = result("rg_search", '[rg_search truncated: first 2]\nread_file(path="tasks", start_line=3)')
        other = result("read_file", "[file tasks.py | lines 1-8 of 8]")
        partial = result("read_file", "[file tasks | lines 3-7 of 8]")
        complete = result("read_file", "[file tasks | lines 3-8 of 8]")
        self.assertEqual(coverage([warning, other, partial]), [1, 1])
        self.assertEqual(coverage([warning, complete]), [1, 0])


if __name__ == "__main__":
    unittest.main()
