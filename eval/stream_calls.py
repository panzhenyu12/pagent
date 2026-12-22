"""Budgeted, resumable model receipts for an offline-replayable experiment."""
from collections import Counter
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess

from build_stream import ROOT, DIR, digest, load, materialize
from compare_review import cost, tokens

QUESTION = """Use a short mental trace (at most 250 reasoning tokens). Do not overthink or recheck repeatedly. Review this Go regression test. Which marked coverage blocks in the production function run at least once when this test alone runs? A mark immediately precedes the first statement of a Go coverage block. Consider the entire test including helpers and subtests. Infer from the provided excerpts only.
Return just the executed letters in alphabetical order, uppercase without separators or commentary.
"""


def draft(src, row):
    return QUESTION + materialize(src, row)


def write(path, obj):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(obj, indent=2, ensure_ascii=False)+"\n")
    tmp.replace(path)


class Ledger:
    def __init__(self, name, binary, config, offline=False):
        if not re.fullmatch("[a-z][a-z0-9-]{0,44}", name):
            raise ValueError("invalid run")
        self.directory = ROOT/"runs"/"stream"/name
        self.cmd = [binary, "stream-batch", "-config", config]
        self.offline = offline
        self.calls = {}
        self.bill = Counter()
        manifest = self.directory/"manifest.json"
        if not offline:
            self.directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            self.lock = (self.directory/"lock").open("a")
            fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            opts = self.request([])["Options"]
            if not manifest.exists():
                write(manifest, opts)
            if opts != json.loads(manifest.read_text()):
                raise ValueError("configuration drift")
        self.opts = json.loads(manifest.read_text())

    def request(self, data):
        result = subprocess.check_output(self.cmd, cwd=ROOT, input=json.dumps(data), text=True)
        return json.loads(result)

    def batch(self, tasks):
        width = self.opts["concurrency"]
        for start in range(0, len(tasks), width):
            group = tasks[start:start+width]
            pending = []
            for key, text, mentor in group:
                path = self.directory/(key+".json")
                if not path.exists():
                    pending.append(dict(ID=key, Text=text, Mentor=mentor))
            if pending:
                if self.offline or (self.directory/"STOP").exists():
                    raise RuntimeError("missing receipts or STOP")
                if cost(self.bill)+len(pending)*self.opts["task_budget"] > self.opts["limit"]:
                    raise RuntimeError("budget reserve")
                inflight = self.directory/"inflight.json"
                with inflight.open("x") as f:
                    json.dump([j["ID"] for j in pending], f)
                out = self.request(pending)
                if out["Options"] != self.opts:
                    raise ValueError("configuration drift")
                for job, res in zip(pending, out["Results"], strict=True):
                    if job["ID"] != res["ID"]:
                        raise ValueError("job mismatch")
                    res["digest"] = digest(str(job["Mentor"])+job["Text"])
                    write(self.directory/(job["ID"]+".json"), res)
                inflight.unlink()
            for key, text, mentor in group:
                res = json.loads((self.directory/(key+".json")).read_text())
                if key in self.calls or res["ID"] != key or res["digest"] != digest(str(mentor)+text) or res["Failed"]:
                    raise ValueError("invalid or incomplete receipt "+key)
                self.calls[key] = res
                self.bill.update(res["Usage"])
                if cost(self.bill)>self.opts["limit"] or cost(Counter(res["Usage"])) > self.opts["task_budget"]:
                    raise RuntimeError("budget")
            if pending:
                print(group[-1][0], len(self.calls), tokens(self.bill), flush=True)
        return [self.calls[k] for k, _, _ in tasks]


def drafts(ledger, src, split, rows):
    return ledger.batch([(f"{split}-draft-{i:03d}", draft(src, row), False)
                         for i, row in enumerate(rows)])


if __name__ == "__main__":
    import sys
    src, panels = load()
    ledger = Ledger(*sys.argv[1:])
    drafts(ledger, src, "train", panels["train"])
