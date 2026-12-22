"""Independent test-selection probes from historical pagent patches."""
import json
import os
import re
import subprocess
import tempfile

from build_stream import DIR, MARKS, ROOT, digest

# Pin exact production hunks by revision, file and forward diff index (zero-based).
TRUNCATION = "58fe47d9d92bd9f724fd9f79397269e688948c35"
SAMPLING = "5fb626f9c4f8912cfd3b29982cd3eec2c4cc2c75"
SEARCH = "50c92980604afb3ca4c6fe9bab8b430492ac771e"
SCHEMA = "800620e8fb99b98fc96d07e4fdcbc5abb83c6ef2"
THINKING = "e74429815c515324a810e0b0b355050af786a5bd"
PROBES = [
    (TRUNCATION, {"openai_chat": [0], "anthropic": [2]}),
    (TRUNCATION, {"openai_responses": [1]}),
    (TRUNCATION, {"gemini": [0], "anthropic": [1]}),
    (TRUNCATION, {"openai_chat": [1], "openai_responses": [0]}),
    (SAMPLING, {"anthropic": [0]}),
    (SAMPLING, {"gemini": [0], "openai_chat": [0]}),
    (SEARCH, {"openai_responses": [2, 4]}),
    (SEARCH, {"openai_responses": [4]}),
    (SCHEMA, {"openai_chat": [1], "gemini": [0]}),
    (THINKING, {"anthropic": [0]}),
]


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT)


def changes(index):
    rev, files = PROBES[index]
    parts = []
    for name, indices in files.items():
        diff = git("diff", "--no-ext-diff", "--no-color", "--diff-algorithm=myers", "--no-indent-heuristic",
                   "-U3", rev+"^", rev, "--", "internal/provider/"+name+".go").decode()
        header, *chunks = re.split(r"(?m)(?=^@@ -)", diff)
        parts.append(header+"".join(chunks[i] for i in indices))
    return "".join(parts)


def check(root, env):
    p = subprocess.run(["go", "test", "-json", "-count=1", "./internal/provider"],
                       cwd=root, env=env, capture_output=True, timeout=120)
    events = [json.loads(line) for line in p.stdout.splitlines()]
    tests = {x["Test"]: x["Action"] for x in events if "Test" in x and "/" not in x["Test"]
             and x["Action"] in ("fail", "pass")}
    if len(tests) < 6 or p.returncode != int("fail" in tests.values()):
        raise ValueError("incomplete historical package run")
    return tests


def measure(index):
    rev, _ = PROBES[index]
    env = {k: os.environ[k] for k in ("HOME","PATH","TMPDIR","GOCACHE","GOPATH") if k in os.environ}
    env.update(GOPROXY="off", GOWORK="off", GOTOOLCHAIN="local")
    patch = changes(index)
    with tempfile.TemporaryDirectory() as root:
        subprocess.run(["tar", "-xf", "-"], cwd=root, input=git("archive", rev), check=True)
        initial = check(root, env)
        subprocess.run(["git", "apply", "-R", "-"], input=patch, text=True, cwd=root, check=True)
        broken = check(root, env)
        subprocess.run(["git", "apply", "-"], input=patch, text=True, cwd=root, check=True)
        restored = check(root, env)
    if set(initial) != set(broken) or "fail" in initial.values() or restored != initial:
        raise ValueError("unstable historical package")
    failed = [k for k, status in broken.items() if status == "fail"]
    if not 0 < len(failed) < len(MARKS):
        raise ValueError("no discriminating failures")
    order = lambda s: digest(str(index)+s)
    choices = sorted(failed+sorted(set(initial)-set(failed), key=order)[:len(MARKS)-len(failed)], key=order)
    return dict(index=index, sha=digest(patch), tests=choices,
                truth="".join(m for m, t in zip(MARKS, choices) if t in failed))


if __name__ == "__main__":
    rows = []
    for i in range(len(PROBES)):
        rows.append(measure(i))
        print("verified", i+1, flush=True)
    path = DIR/"impact.json"
    if path.exists():
        if rows != json.loads(path.read_text()):
            raise ValueError("historical replay drift")
    else:
        with path.open("x") as f:
            json.dump(rows, f, indent=2)
            f.write("\n")
