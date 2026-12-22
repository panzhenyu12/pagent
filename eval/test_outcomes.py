"""Content regressions, reproducibility and frozen outcome accounting."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_outcomes import build
from replay_outcomes import (DIR, ROOT, RULES, SAVED, audit, classify, content, expected_ids, read)
from review_audit import grade


class OutcomeTests(unittest.TestCase):
    def test_fixtures_and_membership(self):
        with TemporaryDirectory() as temp:
            base = Path(temp)
            for prefix, (_, split, _, probes, cases) in RULES.items():
                build(base, bool(prefix), prefix == "v3-")
                expected = expected_ids(cases)
                examples = read(DIR/probes)
                for i, (key, *_, fault) in enumerate(cases):
                    spec = read(ROOT/(split if i < 4 else split+"-transfer")/(key+".json"))
                    values = [str(n) for n in sorted(expected[key], reverse=True)]
                    for sep in (" ", "\n", ",", "；", "，"):
                        self.assertTrue(grade(spec, sep.join(values)))
                    self.assertFalse(grade(spec, ",".join(values[:-1]+[values[0]])))
                    self.assertFalse(grade(spec, ",".join(values+["9999"])))
                    self.assertEqual(grade(spec, examples[key]["draft"]), fault == "clean")
            for f in base.rglob("*"):
                if f.is_file():
                    self.assertEqual(f.read_bytes(), (ROOT/f.relative_to(base)).read_bytes())

    def test_unambiguous_list(self):
        for answer, kind in (("2、3", "presentation"), ("2,3,2", "duplicate"), ("2", "missing"),
                             ("2,3,4", "extra"), ("**1,2**\nnotes on 3", "both"),
                             ("two options\n2,3\nor\n1,3", "unknown"), ("versions 2 and 3", "unknown")):
            self.assertEqual(classify(answer, {2, 3}, False)[0], kind)
        with self.assertRaises(ValueError):
            classify("3,4", {2, 3}, True)

    def test_receipts(self):
        data = read(SAVED)
        for prefix in RULES:
            for kind in ("natural", "controlled"):
                d = data[prefix+kind]
                pairs = audit(d, prefix, kind == "controlled")
                if kind == "controlled":
                    self.assertEqual(content(pairs, "draft")["errors"], 6)
                self.assertEqual(len(pairs), 8 if kind == "controlled" else 24)
                d["result"]["total"]["tokens"] += 1
                with self.assertRaises(ValueError):
                    audit(d, prefix, kind == "controlled")
                d["result"]["total"]["tokens"] -= 1
                next(iter(d["status"].values()))[0]["draft"][0] = "invalid"
                with self.assertRaises(ValueError):
                    audit(d, prefix, kind == "controlled")


if __name__ == "__main__":
    unittest.main()
