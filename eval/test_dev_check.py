import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_dev_check import build
from replay_dev_check import DIR, SAVED, audit_dependencies, read, validate


class DeveloperCheckTests(unittest.TestCase):
    def test_cases_and_independent_behavior_tables(self):
        cases = read(DIR/"cases.json")
        self.assertEqual(cases, build())
        self.assertEqual(len({case["prompt"] for case in cases}), 12)
        groups = {"omission", "false-pass", "dependency", "retest"}
        for heldout, size in ((True, 4), (False, 8)):
            split = [case for case in cases if case["heldout"] == heldout]
            self.assertEqual(len(split), size)
            self.assertEqual({case["group"] for case in split}, groups)
            for case in split:
                self.assertNotEqual(case["initial"], case["target"])
                self.assertEqual(len(case["tests"]), 6)

    def test_audit_keeps_task_across_review_and_detects_inlined_caller(self):
        task = next(c for c in build() if c["group"] == "dependency")
        first, second = task["functions"]
        edit = {"path": second.lower()+".go"}
        messages = [
            {"origin": "user", "message": {"role": "user", "content": task["prompt"]}},
            {"origin": "hook", "message": {"role": "user", "content": "Review"}},
            {"message": {"tool_calls": [{"id": "1", "name": "write_file", "arguments": edit}]}},
            {"message": {"tool_results": [{"call_id": "1", "tool_name": "write_file"}]}},
        ]
        with TemporaryDirectory() as folder:
            for expr, expected in [(first+"(n)+5", 1), ("2*n+6", 0)]:
                edit["content"] = expr
                (Path(folder)/"controlled.jsonl").write_text("\n".join(map(json.dumps, messages)))
                self.assertEqual(audit_dependencies(Path(folder), 1, True), (expected, 1))

    def test_inconsistent_repairs(self):
        validate(read(SAVED))
        for field in ("Repaired", "CodeAfter", "FalseAfter", "ContentErrors"):
            data = read(SAVED)
            data["arms"]["generic"]["Controlled"][field] += 1
            with self.assertRaises(ValueError):
                validate(data)

    def test_scripted_prefix_cannot_be_charged(self):
        data = read(SAVED)
        data["arms"]["compact"]["Controlled"]["Base"]["tokens"] += 1
        with self.assertRaises(ValueError):
            validate(data)
