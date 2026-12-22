"""Offline regression checks for M3c fixtures and paired decisions."""
import csv
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_conflict_cases import CASES, CONFIRM, ROOT, build
from replay_m3c import DIR, SAVED, audit, read
from review_audit import grade


class LifecycleTests(unittest.TestCase):
    def test_fixtures_and_grades(self):
        with TemporaryDirectory() as d:
            folder = Path(d)
            build(folder)
            for f in folder.rglob("*"):
                if f.is_file():
                    self.assertEqual(f.read_bytes(), (ROOT/f.relative_to(folder)).read_bytes(), str(f))
        for cases, split, probes in ((CASES, "dev-conflict", "probes.json"),
                                     (CONFIRM, "dev-contract", "confirm.json")):
            for i, (key, group, value, fault) in enumerate(cases):
                spec = read(ROOT/(split if i < 4 else split+"-transfer")/(key+".json"))
                self.assertEqual(grade(spec, read(DIR/probes)[key]["draft"]), fault == "clean")
                with (ROOT/"fixtures"/key/(group+".csv")).open() as f:
                    rows = list(csv.DictReader(f))
                if "hold" in spec["prompt"]:
                    rows = [r for r in rows if r["state"] != "hold"]
                chosen = [max((r for r in rows if r[group] == k), key=lambda r: int(r["seq"]))
                          for k in {r[group] for r in rows}]
                a, b = (value, group) if f"{value}:{group}:seq" in spec["prompt"] else (group, value)
                items = [":".join((r[a], r[b], r["seq"])) for r in chosen]
                self.assertTrue(grade(spec, ",".join(sorted(items))), key)

    def test_frozen_protocol(self):
        data = read(SAVED)
        audit(data)
        for prefix in ("", "v2-"):
            controlled = data[prefix+"controlled"]
            self.assertEqual(len(controlled["current"]), 8)
            self.assertEqual(len(data[prefix+"natural"]["current"]), 24)
            self.assertEqual(controlled["result"]["draft"]["tokens"], 0)

    def test_refuse_changed_receipts(self):
        for part in ("natural", "controlled", "v2-natural", "v2-controlled"):
            data = read(SAVED)
            data[part]["result"]["total"]["tokens"] += 1
            with self.assertRaises(ValueError):
                audit(data)
            data = read(SAVED)
            data[part]["current"][0] = ["unknown"]
            with self.assertRaises(ValueError):
                audit(data)


if __name__ == "__main__":
    unittest.main()
