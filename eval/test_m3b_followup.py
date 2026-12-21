"""Offline checks of the retry-origin explanation and accounting."""
import unittest

from diagnose_retry_origin import eligible, stale_and_missing, summarize
from replay_m3b_followup import SNAPSHOT, cost, read, subset, tokens


class FollowupTest(unittest.TestCase):
    def test_unique_omissions(self):
        rows = eligible()
        self.assertEqual(len(rows), 10)
        self.assertEqual(summarize(rows), "peer:3:148,quota:5:230,route:2:46")
        for answer, key in [
            ("peer:3:148,quota:5:230,route:1:20", ("p", "r04", "2")),
            ("peer:2:84,quota:5:230,route:2:46", ("q", "r09", "2")),
            ("peer:2:105,quota:5:230,route:2:46", ("p", "r05", "1")),
        ]:
            self.assertEqual([k for k in rows if summarize(rows, k) == answer], [key])
        mixed = "peer:2:105,quota:5:251,route:2:46"
        self.assertFalse(any(summarize(rows, k) == mixed for k in rows))
        self.assertEqual(list(stale_and_missing(rows, mixed)), [
            dict(stale=("p", "r05", "1"), stale_line=104, latest_line=30, omitted=("r", "r11", "1"))
        ])

    def test_redacted_followup(self):
        evidence = read(SNAPSHOT)
        arms = evidence["arms"]
        self.assertEqual(set(arms), {"repeat", "r02/control", "r02/candidate", "r03/control", "r03/candidate"})
        for name, arm in arms.items():
            self.assertEqual(arm["n"], 18)
            self.assertEqual(arm["hits"], 6 if name == "r03/candidate" else 0)
            total = subset(arm, arm["rows"])
            self.assertEqual(total["passed"], arm["passed"])
            self.assertEqual(tokens(total["usage"]), tokens(arm["usage"]))
            self.assertAlmostEqual(cost(total["usage"]), cost(arm["usage"]))
        for r in evidence["rounds"].values():
            for summary in r["audit"].values():
                self.assertFalse(summary["rows"])
        self.assertEqual(arms["repeat"]["passed"], arms["r02/control"]["passed"])
        self.assertLess(cost(arms["r02/control"]["usage"]), cost(arms["repeat"]["usage"]))
        self.assertEqual(evidence["repeat_reasons"], ["soft_hurt"])
        self.assertEqual(evidence["rounds"]["r02"]["outcome"], "rejected")
        self.assertEqual(subset(arms["r03/candidate"], ["retry-boundary", "retry-origin"])["hits"], 6)


if __name__ == "__main__":
    unittest.main()
