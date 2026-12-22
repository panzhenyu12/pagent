from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_final_check import CASES, TRAIN, SEALED, generate
from replay_final_check import ROOT, SAVED, validate
from replay_outcomes import expected_ids
from review_audit import read


class FinalCheckTests(unittest.TestCase):
    def test_fresh_suites(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            generate(root)
            for split in (TRAIN, SEALED):
                self.assertEqual({p.name for p in (root/split).glob("*.json")},
                                 {p.name for p in (ROOT/split).glob("*.json")})
            self.assertTrue(all(p.read_bytes() == (ROOT/p.relative_to(root)).read_bytes()
                                for p in root.rglob("*") if p.is_file()))
        old = [read(p) for s in ("outcome-confirm", "outcome-audit") for p in (ROOT/s).glob("*.json")]
        new = [read(p) for s in (TRAIN, SEALED) for p in (ROOT/s).glob("*.json")]
        for key in ("id", "prompt", "fixture_hash"):
            self.assertTrue({r[key] for r in new}.isdisjoint(r[key] for r in old))
        for key, want in expected_ids([(*case, None) for case in CASES]).items():
            g = read(ROOT/TRAIN/(key+".json"))["grader"]
            self.assertEqual(g["answer_regex"][1:], [rf"\b{x}\b" for x in sorted(want)])

    def test_snapshot_and_limits(self):
        validate(read(SAVED))
        for arm, field in [("after", "model_steps"), ("filled", "reads"), ("reserved", "requested_lines")]:
            data = read(SAVED)
            data["final-check"]["stages"]["b02-train"][arm][field] += 100000
            with self.assertRaises(ValueError):
                validate(data)

    def test_refuse_invalid_cost_or_exposed_audit(self):
        data = read(SAVED)
        data["final-check"]["stages"]["b01-scope"]["task_id"] = "redacted"
        with self.assertRaises(ValueError):
            validate(data)
        data = read(SAVED)
        data["final-check"]["collected"]["tokens"] += 1
        with self.assertRaises(ValueError):
            validate(data)
