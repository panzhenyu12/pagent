"""Offline checks for paired cost accounting and the diagnostic ledger."""
from contextlib import redirect_stdout
import io
import unittest

from build_reconciliation import cases
from replay_m3b_r04 import SAVED, damaged, metrics, read, report, tokens


class TestReconciliation(unittest.TestCase):
    def test_diagnostic_labels(self):
        for spec, raw in cases():
            self.assertTrue(spec["diagnostic"] and spec["read_only"])
            sums = {}
            for line in raw.decode().splitlines()[1:]:
                k, n = line.split(",")
                sums.setdefault(k, []).append(int(n))
            rows = [f"{k}:{len(values)}:{sum(values)}" for k, values in sorted(sums.items())]
            rows.append(f"合计:{sum(map(len, sums.values()))}:{sum(map(sum, sums.values()))}")
            answer = ",".join(rows)
            pattern, = spec["grader"]["answer_regex"]
            self.assertRegex(answer, pattern)
            for i in range(3):
                self.assertNotRegex(damaged(answer, i), pattern)

    def test_reused_drafts_not_charged_twice(self):
        data = read(SAVED)
        fired = [r for r in data["probes"] if r["reviewed"]]
        self.assertEqual(len(fired), 8)
        self.assertEqual(tokens(metrics(fired, True)["usage"]) - tokens(metrics(fired, False)["usage"]), 22403)
        with redirect_stdout(io.StringIO()):
            self.assertEqual(report(data), (863233, 1213205))
            data["probes"][2]["reviewed"] = True
            with self.assertRaises(ValueError):
                report(data)
