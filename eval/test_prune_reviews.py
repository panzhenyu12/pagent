"""Offline tests of factorial expansion, paired costs and conservative pruning."""
from copy import deepcopy
import unittest

from prune_reviews import effects, expand, screen


RULES = [{"name":"generic", "rule":""}, {"name":"a", "rule":"Trace keys."},
         {"name":"b", "rule":"Trace time."}, {"name":"ab", "combine":["a", "b"]}]


def example(draft, generic, a, b, ab):
    row = {"draft": [draft, 1, 50, 0, 0, 1, 0]}
    for arm, passed in zip(RULES, (generic, a, b, ab)):
        row[arm["name"]] = [passed, 2, 100, 0, 0, 2, 0]
    return row


class ScreeningTests(unittest.TestCase):
    def test_render(self):
        checks, masks = expand(RULES)
        self.assertEqual(checks[-1]["rule"], "Trace keys. Trace time.")
        self.assertEqual(masks["ab"], {"a", "b"})
        for invalid in (RULES[:-1], RULES[1:], RULES+[dict(name="ba", combine=["b", "a"])],
                        RULES[:-1]+[dict(name="ab", combine=["b", "b"])],
                        RULES[:-1]+[dict(name="ab", combine=["a", "b"], rule="Override")]):
            with self.assertRaises(ValueError):
                expand(invalid)

    def test_keep_combination_without_reviving_inactive_parts(self):
        positive = example(0, 0, 0, 0, 1)
        stable = example(1, 1, 1, 1, 1)
        result = screen(RULES, [positive], [stable], [positive, stable])
        self.assertEqual(result["next_rules"], [RULES[0], dict(name="ab", rule="Trace keys. Trace time.")])
        self.assertIn("redundant", result["decisions"]["a"]["reasons"])
        self.assertEqual(result["decisions"]["ab"]["reasons"], [])
        self.assertEqual(RULES[-1], dict(name="ab", combine=["a", "b"]))

    def test_redundancy_is_paired(self):
        one = example(0, 0, 1, 0, 0)
        two = example(0, 0, 0, 0, 1)
        stable = example(1, 1, 1, 1, 1)
        decision = screen(RULES, [one, two], [stable], [stable])["decisions"]
        self.assertNotIn("a", decision["ab"]["covered_by"])
        one["ab"][0], two["ab"][0] = 1, 0
        decision = screen(RULES, [one, two], [stable], [stable])["decisions"]
        self.assertIn("a", decision["ab"]["covered_by"])
        self.assertEqual(decision["ab"]["status"], "retire")

    def test_cost_limits_and_regressions(self):
        stable = example(1, 1, 1, 1, 1)
        cheap = deepcopy(stable)
        cheap["b"][2] = 88
        self.assertEqual(screen(RULES, [cheap], [stable], [stable])["decisions"]["b"]["status"], "retest")
        pricey = deepcopy(stable)
        pricey["a"][2] = 160
        loss = example(1, 1, 1, 0, 1)
        fault = example(0, 1, 1, 1, 0)
        result = screen(RULES, [pricey], [loss], [fault])
        self.assertEqual(result["next_rules"], [])
        self.assertIn("cost_limit", result["decisions"]["a"]["reasons"])
        self.assertIn("transfer_loss", result["decisions"]["b"]["reasons"])
        self.assertIn("natural_regression", result["decisions"]["b"]["reasons"])
        self.assertIn("controlled_regression", result["decisions"]["ab"]["reasons"])
        with self.assertRaises(ValueError):
            screen(RULES, [], [stable], [fault])

    def test_marginal_cost_and_conflict(self):
        one = example(0, 0, 1, 0, 1)
        two = example(0, 0, 0, 1, 0)
        one["ab"][2] += 100
        changes = effects([one, two], expand(RULES)[1])
        self.assertEqual(changes["a"]["b"], dict(with_check="ab", gained=1, lost=1, tokens=100, units=100))
        self.assertEqual(changes["b"]["a"]["gained"], 0)


if __name__ == "__main__":
    unittest.main()
