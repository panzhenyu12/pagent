"""Offline verification of the R10 diagnostics and retest shortlist."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_combo_cases import CASES, build
from replay_m3b_r10 import (DEV, EXPERIMENT, MASKS, PRIOR, PROBES, ROOT, SAVED, TRANSFER,
                            audit, fault_groups, interactions, leave_one_out, pairs, read)
from review_audit import grade


class CombinationTests(unittest.TestCase):
    def test_regenerate_fixtures_and_perturbations(self):
        with TemporaryDirectory() as d:
            folder = Path(d)
            build(folder)
            for f in folder.rglob("*"):
                if f.is_file():
                    self.assertEqual(f.read_bytes(), (ROOT / f.relative_to(folder)).read_bytes(), str(f))
        scripts = read(PROBES)
        self.assertEqual(len(scripts), 12)
        for i, (name, *_, fault) in enumerate(CASES):
            spec = read(ROOT / (DEV if i < 4 else TRANSFER) / (name + ".json"))
            self.assertEqual(grade(spec, scripts[name]["draft"]), fault == "clean")
        prior = read(EXPERIMENT / "prior.json")
        self.assertEqual(len(prior), 4)
        self.assertEqual(sum(grade(read(ROOT / PRIOR / (key + ".json")), text)
                             for key, text in prior.items()), 2)

    def test_frozen_snapshot_and_pool(self):
        data = read(SAVED)
        results = audit(data)
        self.assertEqual(results["next_rules"], read(EXPERIMENT / "next.json"))
        self.assertEqual(results["decisions"], read(EXPERIMENT / "decisions.json"))
        self.assertEqual(len(pairs(data["natural"])), 24)
        self.assertEqual(len(pairs(data["controlled"])), 12)
        self.assertEqual(len(fault_groups(data["controlled"])), 6)
        self.assertEqual(len(MASKS), 8)
        self.assertEqual(len(interactions(pairs(data["natural"]))), 2)
        omitted = list(leave_one_out(data["natural"]))
        self.assertEqual(len(omitted), 8)
        self.assertEqual([key for key, delta, _ in omitted if delta == 0], ["suite-reset"])
        self.assertEqual(sum(ratio <= 1.10 for _, _, ratio in omitted), 4)
        active = {r["name"] for r in results["next_rules"][1:]}
        self.assertEqual(active, {k for k, v in results["decisions"].items() if v["status"] == "retest"})

    def test_reject_mismatch_before_pruning(self):
        for key in ("natural", "controlled"):
            data = read(SAVED)
            data[key]["result"]["total"]["tokens"] += 1
            with self.assertRaises(ValueError):
                audit(data)
        for key, new in (("policy", "other"), ("concurrency", 11), ("limit", 1)):
            data = read(SAVED)
            data["controlled"]["plan"][key] = new
            with self.assertRaises(ValueError):
                audit(data)
        data = read(SAVED)
        row = pairs(data["natural"])[0]
        row["fields-state"][0] ^= 1
        with self.assertRaises(ValueError):
            audit(data)
        data = read(SAVED)
        del pairs(data["controlled"])[0]["state"]
        with self.assertRaises(ValueError):
            audit(data)


if __name__ == "__main__":
    unittest.main()
