"""Reproduce coverage tasks from a pinned, tracked pagent tree. No model calls."""
import collections
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
BASE = "ce82e666ed2c9ff7301c4339b21468e5491928e6"
CACHE = ROOT/"runs"/"coverage"/BASE
PACKAGES = ("agent", "rsi", "tool", "harness", "learn", "skill", "experience")
EXCLUDE = re.compile("Template|Contracts|EngineeringTrial|RoundCrash|VetoAndReceipt|TrialIsolation|Attack|Propose_StripsSecrets|Credentials|Preflight|FrozenDiff|DetachedReview|SkillFromSeed|SkillPair|ConfirmationRequires|ExecTool|CommandScope|Concurrent|Panic|Timeout|LoopGuard_StepLimit|Snapshot_Load|TagsRequireActive|ReadOnlyTrial")


def collect():
    CACHE.mkdir(parents=True, exist_ok=True)
    env = {k: os.environ[k] for k in ("HOME", "PATH", "TMPDIR", "GOCACHE", "GOPATH") if k in os.environ}
    env.update(GOPROXY="off", GOWORK="off", GOTOOLCHAIN="local")
    with tempfile.TemporaryDirectory() as tmp:
        tree = Path(tmp)
        archive = subprocess.check_output(["git", "archive", BASE], cwd=ROOT)
        subprocess.run(["tar", "-xf", "-"], input=archive, cwd=tree, check=True)
        for pkg in PACKAGES:
            wd = tree/"internal"/pkg
            out = CACHE/pkg
            out.mkdir(exist_ok=True)
            binary = tree/"measure.test"
            subprocess.run(["go", "test", "-covermode=atomic", "-c", "-o", binary, "."],
                           cwd=wd, env=env, check=True)
            tests = subprocess.check_output([binary, "-test.list", "^Test"], cwd=wd, env=env, text=True)
            n = 0
            for test in tests.splitlines():
                if not re.fullmatch(r"Test\w+", test) or EXCLUDE.search(test):
                    continue
                # A skipped or unstable rerun may never inherit a prior success.
                (out/test).unlink(missing_ok=True)
                profiles = []
                for rep in range(2):
                    path = tree/"profile"
                    p = subprocess.run([binary, "-test.run", "^"+test+"$", "-test.timeout=24s",
                                        "-test.v", "-test.coverprofile="+str(path)],
                                       cwd=wd, env=env, capture_output=True)
                    if p.returncode or ("--- PASS: "+test+" (").encode() not in p.stdout:
                        break
                    if not n:
                        (out/"blocks").write_text(path.read_text())
                    profiles.append([row.rsplit(" ", 1)[0] for row in path.read_text().splitlines()[1:]
                                     if not row.endswith(" 0")])
                if len(profiles) == 2 and profiles[0] == profiles[1]:
                    (out/test).write_text("\n".join(profiles[0])+"\n")
                    n += 1
            print(pkg, n, flush=True)


DIR = ROOT/"eval/experiments/m3d"
MARKS = "ABCDEF"


def digest(s):
    return hashlib.sha256(s.encode()).hexdigest()


def sources():
    import io
    import tarfile
    raw = subprocess.check_output(["git", "archive", BASE, "internal"], cwd=ROOT)
    with tarfile.open(fileobj=io.BytesIO(raw)) as files:
        return {p.name: files.extractfile(p).read().decode().splitlines()
                for p in files if p.isfile() and p.name.endswith(".go")}


def functions(lines):
    start = 0
    for i, line in enumerate(lines, 1):
        if line.startswith("func "):
            start = i
        if start and line == "}":
            yield start, i
            start = 0


def materialize(src, row):
    def part(span):
        file, start, end = span
        return src[file][start-1:end]
    target = part(row["source"])
    for mark, line in zip(MARKS, row["lines"], strict=True):
        idx = line-row["source"][1]
        target[idx] = "/*"+mark+"*/ "+target[idx]
    return "\n".join([row["test"][0], *part(row["test"]), row["source"][0], *target])


def candidates(src, pkg):
    folder = CACHE/pkg
    prefix = "internal/"+pkg+"/"
    tests = {}
    for file, lines in src.items():
        if file.startswith(prefix) and file.endswith("_test.go"):
            for start, end in functions(lines):
                match = re.match(r"func (Test\w+)\(", lines[start-1])
                if match and len("\n".join(lines[start-1:end])) <= 4300:
                    tests[match[1]] = [file, start, end]
    counters = collections.defaultdict(dict)
    for row in (folder/"blocks").read_text().splitlines()[1:]:
        block, _ = row.rsplit(" ", 1)
        file, loc = block.split(":")
        file = "internal/"+file.split("/internal/")[-1]
        line, col = map(int, loc.split(",")[0].split("."))
        text = src[file][line-1]
        if col == len(text)-len(text.lstrip())+1 and not block.endswith(" 0"):
            counters[file][line] = block
    used = collections.Counter()
    for path in sorted(folder.glob("Test*"), key=lambda p: digest(p.name)):
        if path.name not in tests:
            continue
        hit = set(path.read_text().splitlines())
        choices = []
        for file, points in counters.items():
            for a, b in functions(src[file]):
                if len("\n".join(src[file][a-1:b])) > 4700:
                    continue
                pts = [i for i in points if a <= i <= b]
                if len(pts) < len(MARKS):
                    continue
                pts.sort(key=lambda i: digest(f"{path.name}/{file}/{i}"))
                good = [i for i in pts if points[i] in hit]
                bad = [i for i in pts if points[i] not in hit]
                if not good or not bad:
                    continue
                lines = sorted([good[0], bad[0]]+[i for i in pts if i not in (good[0], bad[0])][:4])
                truth = "".join(m for m, i in zip(MARKS, lines) if points[i] in hit)
                score = (used[file, a], -min(len(good), len(bad)), -len(good), file, a)
                row = dict(id=pkg+"/"+path.name, source=[file, a, b], test=tests[path.name],
                           lines=lines, truth=truth)
                body = materialize(src, row)
                if not re.search(r"(/Users/|API_KEY|sk-[a-zA-Z0-9]{12}|PRIVATE KEY|https?://[^ /]+@)", body):
                    row["sha"] = digest(body)
                    choices.append((score, row))
        if choices:
            row = min(choices)[1]
            used[tuple(row["source"][:2])] += 1
            yield row


def select(src):
    by_pkg = {pkg: list(candidates(src, pkg)) for pkg in PACKAGES}
    def sample(packages, n, unique=False):
        rows = [r for pkg in packages for r in by_pkg[pkg]]
        rows.sort(key=lambda r: digest("stream-1"+r["id"]))
        if unique:
            rows = list({tuple(r["source"]): r for r in rows}.values())
        if len(rows) < n:
            raise ValueError("not enough measured tests")
        return rows[:n]
    return {"train": sample(["agent", "rsi"], 84, True),
            "audit-a": sample(["tool", "learn"], 20),
            "audit-b": sample(["harness", "skill", "experience"], 20)}


def validate(src, splits):
    if {k: len(v) for k, v in splits.items()} != {"train": 84, "audit-a": 20, "audit-b": 20}:
        raise ValueError("incomplete panels")
    ids, hashes, packages = set(), set(), set()
    for rows in splits.values():
        seen = set()
        for row in rows:
            package = row["id"].split("/")[0]
            if package in packages or row["id"] in ids or row["sha"] in hashes:
                raise ValueError("duplicate or overlapping task")
            if not all(row[k][0].startswith("internal/"+package+"/") for k in ("test", "source")):
                raise ValueError("mixed source package")
            if row["sha"] != digest(materialize(src, row)):
                raise ValueError("source drift")
            if not 0 < len(row["truth"]) < len(MARKS) or row["truth"] != "".join(
                    m for m in MARKS if m in row["truth"]):
                raise ValueError("invalid hit set")
            if row["lines"] != sorted(set(row["lines"])):
                raise ValueError("invalid markers")
            ids.add(row["id"])
            hashes.add(row["sha"])
            seen.add(package)
        packages.update(seen)


def load():
    src = sources()
    splits = json.loads((DIR/"suite.json").read_text())
    validate(src, splits)
    return src, splits


if __name__ == "__main__":
    if "--collect" in sys.argv:
        collect()
    if "--freeze" in sys.argv:
        with (DIR/"suite.json").open("x") as f:
            json.dump(select(sources()), f, separators=(",", ":"))
            f.write("\n")
    src, splits = load()
    for name, rows in splits.items():
        print(name, len(rows), "tests", len({tuple(r["source"]) for r in rows}), "functions")
        if "--collect" in sys.argv or "--verify" in sys.argv:
            for row in rows:
                pkg, test = row["id"].split("/")
                hits = (CACHE/pkg/test).read_text().splitlines()
                lines = {int(b.split(":")[1].split(".")[0]) for b in hits
                         if b.split(":")[0].endswith("/"+row["source"][0])}
                result = "".join(m for m, i in zip(MARKS, row["lines"]) if i in lines)
                if result != row["truth"]:
                    raise ValueError("coverage drift in "+name)
