"""Offline checks of frozen transfer probes, the procedure and its cost ledger."""
from contextlib import redirect_stdout
import io
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_skill_transfer import build
from build_skill_stress import build as build_stress
from replay_m3b_r06 import ROOT, SAVED, read, report


class TestSkillExperiment(unittest.TestCase):
    def test_frozen_transfer(self):
        with TemporaryDirectory() as tmp:
            generated = Path(tmp)
            build(generated)
            build_stress(generated)
            specs = []
            for suite in ("skill-transfer", "skill-stress"):
                written = list((generated / suite).glob("*.json"))
                self.assertEqual({p.name for p in written}, {p.name for p in (ROOT / suite).glob("*.json")})
                specs.extend(written)
            for path in specs:
                task = read(path)
                self.assertTrue(task["read_only"] and task["diagnostic"])
                self.assertNotIn("command", task["grader"])
            for path in generated.rglob("*"):
                if path.is_file():
                    self.assertEqual(path.read_bytes(), (ROOT / path.relative_to(generated)).read_bytes())

    def test_reject_drift(self):
        with redirect_stdout(io.StringIO()):
            report(read(SAVED))
            for field in ("training", "transfer"):
                data = read(SAVED)
                data[field]["tool"]["calls"] += 1
                with self.assertRaises(ValueError):
                    report(data)
            data = read(SAVED)
            data["tokens"] += 1
            with self.assertRaises(ValueError):
                report(data)
            data = read(SAVED)
            data["seed"]["digest"] = "changed"
            with self.assertRaises(ValueError):
                report(data)
