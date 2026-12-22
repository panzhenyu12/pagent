"""Regression checks for the development fixtures, selection and accounting."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_route_cases import build
from replay_m3b_r09 import ROOT, SAVED, FIXED, pairs_for, read, verify


class RouteTests(unittest.TestCase):
    def test_frozen_data(self):
        with TemporaryDirectory() as tmp:
            folder = Path(tmp)
            build(folder)
            self.assertEqual(len(list(folder.glob("dev-route/*.json"))), 8)
            self.assertEqual(len(list(folder.glob("dev-route-transfer/*.json"))), 4)
            for p in folder.rglob("*"):
                if p.is_file():
                    self.assertEqual((ROOT / p.relative_to(folder)).read_bytes(), p.read_bytes(), str(p))

    def test_receipts(self):
        saved = read(SAVED)
        for group, controlled in (("natural", False), ("probes", True)):
            data = saved[group]
            verify(data, controlled)
            for pair in pairs_for(data):
                self.assertEqual(pair["current"], pair[FIXED] if pair["current_reasons"] else pair["draft"])
            data["result"]["on_demand"]["from_draft"]["tokens_after"] += 1
            with self.assertRaises(ValueError):
                verify(data, controlled)

    def test_reject_changed_gate_or_prefix(self):
        data = read(SAVED)["probes"]
        d = data["result"]["on_demand"]["decisions"]
        d[0], d[1] = d[1], d[0]
        with self.assertRaises(ValueError):
            verify(data, True)
        d[0], d[1] = d[1], d[0]
        data["rows"][d[0]["task_id"]][0]["draft"][0] ^= 1
        with self.assertRaises(ValueError):
            verify(data, True)

    def test_distinguish_skipped_mistakes_from_triggered_checks(self):
        data = read(SAVED)["probes"]
        by_key = {d["task_id"]: d["reasons"] for d in data["result"]["on_demand"]["decisions"]}
        self.assertEqual(by_key["open-incidents"], ["unread_range"])
        self.assertEqual(by_key["ci-publish"], ["missing_source"])
        self.assertIsNone(by_key["flaky-tests"])
        self.assertIsNone(by_key["build-sample"])
        self.assertIsNone(by_key["review-signatures"])
        self.assertFalse(data["rows"]["review-signatures"][0]["draft"][0])


if __name__ == "__main__":
    unittest.main()
