"""Pre-registered criteria and trace-free regression tests for the seventh round."""
from contextlib import redirect_stdout
from copy import deepcopy
import io
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_skill_fresh import build
from replay_m3b_r07 import PRIMARY, REPEATS, ROOT, SAVED, read, report, stability


class TestSkillPair(unittest.TestCase):
    def test_fresh_labels(self):
        with TemporaryDirectory() as tmp:
            generated = Path(tmp)
            build(generated)
            self.assertEqual({p.name for p in (generated / PRIMARY).glob("*.json")},
                             {p.name for p in (ROOT / PRIMARY).glob("*.json")})
            for path in generated.rglob("*"):
                if path.is_file():
                    self.assertEqual(path.read_bytes(), (ROOT / path.relative_to(generated)).read_bytes())

    def test_stability_requires_both_orders_multiple_tasks_and_no_repeat_loss(self):
        splits = {PRIMARY: ["x", "y"], REPEATS[0]: ["u"], REPEATS[1]: ["v"]}
        up, flat, down = [[0, 1], [1, 1]], [[1, 1], [1, 1]], [[1, 1], [0, 1]]
        rows = {"x": [up, flat], "y": [flat, up], "u": [flat, flat], "v": [flat, flat]}
        self.assertTrue(stability(rows, splits, 2)["stable"])
        for changes in ({"x": [up, up], "y": [flat, flat]}, {"y": [up, flat]},
                        {"u": [flat, down]}, {"v": [down, flat]}):
            self.assertFalse(stability(rows | changes, splits, 2)["stable"])

    def test_snapshot(self):
        with redirect_stdout(io.StringIO()):
            data = read(SAVED)
            self.assertEqual(report(data), data["stability"])
            first = next(iter(data["rows"]))
            for path, replacement in [
                (["plan", "arms", 0, "SystemSHA256"], "other"),
                (["plan", "tasks", first], "other"),
                (["plan", "k_per_order"], 0),
                (["rows", first, 0], []),
                (["rows", first, 0, 1, 1], 0),
                (["total", "tokens"], 0),
                (["stability", "stable"], not data["stability"]["stable"]),
            ]:
                updated = deepcopy(data)
                target = updated
                for key in path[:-1]:
                    target = target[key]
                target[path[-1]] = replacement
                with self.assertRaises(ValueError):
                    report(updated)
