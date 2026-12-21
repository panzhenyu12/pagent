"""Offline checks for paired RSI 03 accounting, without model access."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_temporal import build
from compare_review import ROOT, cost, split_trace, tokens


def message(role, text, origin=None, subtype=None):
    return {"type": "message", "origin": origin, "origin_subtype": subtype,
            "message": {"role": role, "content": text}}


def step(n):
    return {"type": "step", "step": {
        "provider": "openai_responses", "model": "deepseek-flash", "thinking": "high",
        "phase": "loop", "step": n, "max_tokens": 8192,
        "tools": ["rg_search", "read_file", "read_artifact"],
        "usage": {"uncached_input": 10, "cache_read": 20, "cache_write": 0,
                  "output": 4, "reasoning": 2}, "weighted_units": 30}}


def end(text, steps):
    return {"type": "turn", "turn": {"answer": text, "steps": steps}}


class ReviewTests(unittest.TestCase):
    def test_continuation_and_review_cost(self):
        events = [message("user", "task", "user"), step(1), message("assistant", "dra"),
                  message("user", "continue", "synthetic", "continuation"), step(2),
                  message("assistant", "ft"), message("user", "verify", "hook", "before_complete"),
                  step(3), {"type": "message", "message": {"role": "assistant",
                            "content": "partial", "tool_calls": [{"name": "rg_search"}]}},
                  step(4), message("assistant", "corrected"), end("corrected", 4)]
        draft, before, final, usage, steps, extra = split_trace(events, "task")
        self.assertEqual((draft, final, steps, extra), ("draft", "corrected", 4, 1))
        self.assertEqual((tokens(before), tokens(usage)), (68, 136))
        self.assertEqual((cost(before), cost(usage)), (60, 120))
        with self.assertRaises(ValueError):
            split_trace(events[:-1] + events[6:], "task")

    def test_skipped_and_invalid(self):
        events = [message("user", "task", "user"), step(1), message("assistant", "done"), end("done", 1)]
        self.assertEqual(split_trace(events, "task")[:3], (None, None, "done"))
        with self.assertRaises(ValueError):
            split_trace(events, "different")
        events[1]["step"]["weighted_units"] = 0
        with self.assertRaises(ValueError):
            split_trace(events, "task")

    def test_frozen_temporal_probes(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            build(root)
            for p in root.rglob("*"):
                if p.is_file():
                    self.assertEqual(p.read_bytes(), (ROOT / p.relative_to(root)).read_bytes())


if __name__ == "__main__":
    unittest.main()
