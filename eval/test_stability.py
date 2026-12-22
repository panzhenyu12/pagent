import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_stability import build, CASES, TRAIN, SEALED
from replay_stability import ROOT, SAVED, check_stage, expected_ids, read


class StabilityTests(unittest.TestCase):
    def test_frozen_inputs(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            build(root)
            for split in (TRAIN, SEALED):
                expected = sorted(p.name for p in (ROOT/split).glob("*.json"))
                self.assertEqual(expected, sorted(p.name for p in (root/split).glob("*.json")))
            self.assertTrue(all(p.read_bytes() == (ROOT/p.relative_to(root)).read_bytes()
                                for p in root.rglob("*") if p.is_file()))

    def test_independent_training_oracle(self):
        oracle = expected_ids([(*case, None) for case in CASES])
        for key, want in oracle.items():
            spec = read(ROOT/TRAIN/(key+".json"))
            self.assertFalse(spec.get("diagnostic"))
            self.assertEqual(spec["grader"]["answer_regex"][1:], [rf"\b{n}\b" for n in sorted(want)])

    def test_sealed_receipt_only(self):
        m = read(SAVED)["result"]["blocks"][0]["scoped"]
        n = m["prior"]["pairs"]
        check_stage(m, n, "scoped")
        for item in ("task_id", "answer", "prompt", "trace_path", "task_deltas"):
            self.assertNotIn(item, json.dumps(m))
        m["decision"] = {}
        with self.assertRaises(ValueError):
            check_stage(m, n, "scoped")
        del m["decision"]
        m["paid"]["tokens"] += 1
        with self.assertRaises(ValueError):
            check_stage(m, n, "scoped")

    def test_zero_trigger_cannot_validate_transfer(self):
        m = read(SAVED)["result"]["blocks"][0]["scoped"]
        m["triggered"] = 0
        for arm in ("prior", "located"):
            p = m[arm]
            p.update(fixed=0, hurt=0, passed_after=p["passed_before"])
            m["audit"]["before"] = m["audit"]["after"] = p["passed_before"]/p["pairs"]
            m[arm+"_content"].update(repaired=0, regressions=0)
        m["audit"]["pass"] = True
        self.assertFalse(check_stage(m, m["prior"]["pairs"], "scoped"))
