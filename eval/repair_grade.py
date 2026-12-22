"""Run pinned QuixBugs equality tests only inside disposable, disconnected containers."""
import ast
import json
import subprocess

from series_cases import ROOT, check, load

BASE = ROOT/"eval/experiments/m3f-loop"
PANEL = load(BASE/"panel.json")
UPSTREAM = ROOT/"runs/repair-loop/upstream"

GRADER = """
import copy, json, signal, sys
def timeout(*_):
    raise TimeoutError()
signal.signal(signal.SIGALRM, timeout)
name, source, cases = json.load(sys.stdin)
ns = {}
exec(compile(source, '<candidate>', 'exec'), ns)
errors = []
for i, (args, want) in enumerate(cases):
    try:
        signal.setitimer(signal.ITIMER_REAL, 0.5)
        got = ns[name](*copy.deepcopy(args))
        if got != want:
            errors.append([i, repr(got)[:120]])
    except Exception as exc:
        errors.append([i, type(exc).__name__])
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)
print(json.dumps(errors))
"""


def task(name):
    def read(path):
        return subprocess.check_output(["git", "show", PANEL["revision"]+":"+path],
                                       cwd=UPSTREAM, text=True)
    cases = [json.loads(s) for s in read(f"json_testcases/{name}.json").splitlines() if s.strip()]
    if name == "knapsack":  # Upstream pytest skips this unless --runslow.
        cases = [case for case in cases if case[0][0] != 6404180]
    return (read(f"python_programs/{name}.py").strip(), cases,
            read(f"correct_python_programs/{name}.py"))


def grade(name, source, cases):
    cmd = ["docker", "run", "--rm", "-i", "--network=none", "--read-only",
           "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=32",
           "--memory=160m", "--cpus=1", "--user=65534:65534", "--entrypoint=python",
           PANEL["image"], "-I", "-S", "-B", "-c", GRADER]
    errors = json.loads(subprocess.check_output(
        cmd, text=True, input=json.dumps([name, source, cases]), timeout=18))
    score = dict(total=len(cases), failed=len(errors))
    if errors:
        i, got = errors[0]
        args, expected = cases[i]
        score["example"] = dict(args=args, expected=expected, actual=got)
    return score


def controls(name, data):
    src, cases, reference = data
    original = grade(name, src, cases)
    check(cases and original["failed"] and not grade(name, reference, cases)["failed"],
          "invalid test controls: "+name)
    return original


def patch(source, edit):
    if not isinstance(edit, dict):
        return None
    pos, code = edit.get("line"), edit.get("code")
    lines = source.splitlines()
    if (type(pos) is not int or not 1 < pos <= len(source.split('"""')[0].splitlines())
            or not isinstance(code, str) or len(code) > 180 or len(code.splitlines()) != 1):
        return None
    old = lines[pos-1]
    if not old.strip() or old.strip() == code.strip() or not old.startswith(" "):
        return None
    lines[pos-1] = old[:len(old)-len(old.lstrip())]+code.strip()
    candidate = "\n".join(lines)
    try:
        tree = ast.parse(candidate)
        compile(tree, "<edit>", "exec")
    except (ValueError, SyntaxError):
        return None
    # Restrict edits to existing algorithm vocabulary and simple builtins.
    allowed = {n.id for n in ast.walk(ast.parse(source)) if isinstance(n, ast.Name)}
    allowed.update(("max", "min", "len", "range", "abs", "sum"))
    if any((isinstance(n, ast.Name) and n.id not in allowed)
           or (isinstance(n, ast.Attribute) and n.attr.startswith("_"))
           or isinstance(n, ast.Import)
           or (isinstance(n, ast.ImportFrom) and n.module != "collections")
           for n in ast.walk(tree)):
        return None
    return candidate


if __name__ == "__main__":
    deck = load(BASE/"deck.json")
    for name in deck["train"]+deck["audit"]:
        print(name, controls(name, task(name))["failed"], flush=True)
