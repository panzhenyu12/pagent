"""Regenerate M3c tasks and verify the numerical receipts offline."""
import csv
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_filtered import build, CASES
from replay_m3_close import DIR, ROOT, SAVED, audit, read
from review_audit import grade
from replay_confirm import SAVED as STABILITY, replay


class ClosingTests(unittest.TestCase):
    def test_filtered_tasks(self):
        with TemporaryDirectory() as d:
            root = Path(d)
            build(root)
            for f in root.rglob("*"):
                if f.is_file():
                    self.assertEqual(f.read_bytes(), (ROOT/f.relative_to(root)).read_bytes())
        probes = read(DIR/"probes.json")
        for i, (key, group, value, condition, omit, fault) in enumerate(CASES):
            spec = read(ROOT/("dev-filter" if i < 4 else "dev-filter-transfer")/(key+".json"))
            with (ROOT/"fixtures"/key/(value+".csv")).open() as f:
                rows = list(csv.DictReader(f))
            latest = {}
            for row in rows:
                if row[condition] == omit:
                    continue
                prev = latest.get(row[group])
                if not prev or int(prev["seq"]) < int(row["seq"]):
                    latest[row[group]] = row
            self.assertLess(len(latest), len(set(r[group] for r in rows)))
            a, b = (value, group) if f"{value}:{group}:seq" in spec["prompt"] else (group, value)
            expected = sorted(":".join((r[a], r[b], r["seq"])) for r in latest.values())
            self.assertTrue(grade(spec, ",".join(expected)))
            self.assertEqual(grade(spec, probes[key]["draft"]), fault == "clean")

    def test_incomplete_or_changed_training_data(self):
        for field in ("missing", "token"):
            block = read(STABILITY)["blocks"][0]
            rows = next(iter(block["arms"]["control"]["rows"].values()))
            if field == "missing":
                rows.pop()
            else:
                rows[0][1] += 1
            with self.assertRaises(ValueError):
                replay("must-fail-before-exec", block)

    def test_filtered_protocol(self):
        data = read(SAVED)
        audit(data)
        self.assertEqual(len(data["natural"]["current"]), 24)
        self.assertEqual(len(data["controlled"]["current"]), 8)
        for part in ("natural", "controlled"):
            data = read(SAVED)
            data[part]["result"]["total"]["tokens"] += 1
            with self.assertRaises(ValueError):
                audit(data)
            data = read(SAVED)
            data[part]["current"][0] = ["invalid"]
            with self.assertRaises(ValueError):
                audit(data)


if __name__ == "__main__":
    unittest.main()
