"""Offline regression tests for the calculation experiment's independent checks."""
import json
import unittest

from compare_calculation import FOCUSED, differences, ledger, references, replay


class CalculationChecks(unittest.TestCase):
    def test_latest_before_filter_and_last_hop(self):
        # Same request ID across tenants, later environment switch, and a
        # client error. Only the highest hop on the winning attempt counts.
        edge = [
            ("b", "x", 10, "prod", 503), ("a", "x", 1, "prod", 503),
            ("b", "x", 2, "prod", 504), ("a", "x", 2, "test", 500),
            ("b", "y", 3, "prod", 429),
        ]
        hops = [("b", "x", 10, 10, 7), ("b", "x", 10, 2, 50),
                ("b", "x", 2, 1, 90), ("b", "y", 3, 1, 33)]
        self.assertEqual(ledger(edge, hops), {("b", "x"): 7})

    def test_reactivate_after_removal_and_exclude_base(self):
        events = [(9, "dev", "b", "apply"), (5, "bot", "b", "code+release"),
                  (1, "dev", "b", "apply"), (4, "dev", "b", "revert"),
                  (6, "bot", "a", "release"), (2, "dev", "c", "release"),
                  (7, "dev", "d", "apply")]
        self.assertEqual(replay(events, {"d"}), ["c@2", "b@5"])

    def test_frozen_references_and_failure_signatures(self):
        specs = {p.stem: json.loads(p.read_text()) for p in FOCUSED.glob("*.json")}
        expected, alternatives = references(specs)
        self.assertEqual(alternatives["a:9:1395,b:9:1243,c:10:1467"], ["include 7 final 429s"])
        self.assertEqual(alternatives["a:6:1089,b:7:763,c:7:1241"], ["omit b/q04 (219)"])
        answer = expected["replay-series"]
        for item in ("k11@20", "k14@55"):
            self.assertEqual(differences(answer, answer.replace(item + ",", "")), ["missing " + item])

    def test_item_diff_preserves_duplicates_order_and_format(self):
        self.assertEqual(differences("x@1,y@2", "x@1"), ["missing y@2"])
        self.assertEqual(differences("x@1", "x@1,x@1"), ["extra x@1"])
        self.assertEqual(differences("x@1,y@2", "y@2,x@1"), ["order"])
        self.assertEqual(differences("x@1,y@2", "x@1，y@2"), ["separator"])
        self.assertEqual(differences("x@1", " x@1\n"), [])


if __name__ == "__main__":
    unittest.main()
