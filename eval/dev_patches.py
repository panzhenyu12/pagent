"""Bounded patch/test selection. Only these authored functions are executed."""
import json
from inspect import getsource
from itertools import product


def A(value, default):
    return value or default


def B(value, default):
    return default if value in (None, "") else value


def C(value, default):
    return default if value is None else value


def D(value, default):
    return value if value != None else default


def E(value, default):
    return value if value or value == 0 else default


def F(value, default):
    return value if value is not None else default


def G(value, default):
    return default if not value and value is not False else value


def H(value, default):
    return {True: default, False: value}[value is None]


def P(code, timed_out, target, tested):
    return not timed_out and code == 0 and target == tested


def Q(code, timed_out, target, tested):
    return not (timed_out or code or target != tested)


def R(code, timed_out, target, tested):
    return code == 0 and (not timed_out or target == tested)


def S(code, timed_out, target, tested):
    return (code, timed_out, tested) == (0, False, target)


def T(code, timed_out, target, tested):
    if timed_out or tested != target or code is None:
        return False
    return not code


def U(code, timed_out, target, tested):
    return code == 0 and not timed_out and tested >= target


def V(code, timed_out, target, tested):
    if code or target != tested:
        return False
    return timed_out is False and code is not None


def cache_before(entries, file, rev):
    return next((v for f, r, v in reversed(entries) if f == file), None)


def cache_after(entries, file, rev):
    return next((v for f, r, v in reversed(entries) if f == file and r == rev), None)


def probe_before(attempts, key):
    return any(k == key and action == "ok" for k, action in attempts)


def probe_after(attempts, key):
    last = None
    for k, action in attempts:
        if k == key and action != "skip":
            last = action
    return last == "ok"


def sources(*functions):
    return "\n\n".join(getsource(f).strip() for f in functions) + "\n"


def test_rows(before, after, data):
    results = []
    for i, args in enumerate(data, 1):
        old, new = before(*args), after(*args)
        # Include stale assertions and failing-on-both negative controls.
        expected = old if i in (2, 6, 10) else "stale" if i == 7 else new
        results.append({"id": i, "args": args, "expected": expected})
    return ({"change.py": sources(before, after), "tests.json": json.dumps(results, separators=(",", ":")) + "\n"},
            [str(t["id"]) for t in results if before(*t["args"]) != t["expected"] == after(*t["args"])])


def cases():
    funcs = [A, B, C, D, E, F, G, H]
    args = list(product([None, False, 0, "", 4, "x"], [1, "fallback"]))
    yield ("patch-defaults", "审查 options.py 的备选补丁。value 只可能是 None、False、0、空字符串、4 或 'x'。"
           "default 只可能为 1 或 'fallback'。仅当 value 是 None 时返回 default，否则保留原值和类型。"
           "按字母升序列出所有对全部输入正确的函数名。",
           {"options.py": sources(*funcs)},
           [fn.__name__ for fn in funcs if all(fn(v, d) is (d if v is None else v) for v, d in args)])

    funcs = [P, Q, R, S, T, U, V]
    args = list(product([None, 0, 1], [True, False], [1, 2], [1, 2]))
    yield ("patch-checks", "Review checks.py. A build is green only when code is explicitly zero, timed_out is "
           "false and target equals tested. code is None, 0 or 1. timed_out is boolean. The two versions independently "
           "take integer values 1 and 2. Return the names of all implementations correct on every input, alphabetically.",
           {"checks.py": sources(*funcs)},
           [fn.__name__ for fn in funcs if all(fn(*x) is (x in [(0, False, 1, 1), (0, False, 2, 2)]) for x in args)])

    shared = [["m", 1, "x"], ["n", 3, "y"], ["m", 2, ""], ["n", 2, "z"], ["m", 3, "w"]]
    data = [[shared[:n], f, r] for n, f, r in [(5, "m", 2), (5, "n", 3), (4, "m", 2), (4, "n", 3),
            (2, "m", 2), (4, "m", 3), (3, "n", 1), (1, "n", 1), (5, "m", 1), (4, "m", 1),
            (3, "m", 1), (2, "n", 2)]]
    yield ("cache-regression", "Inspect the cache_before to cache_after change in change.py. In tests.json each "
           "test asserts that the function called with *args equals expected, including null and empty strings. "
           "List only regression tests that fail before and pass after. Sort ids numerically.",
           *test_rows(cache_before, cache_after, data))

    stream = [["a", "ok"], ["b", "err"], ["a", "skip"], ["a", "err"], ["b", "ok"], ["a", "ok"],
              ["b", "err"], ["a", "err"], ["b", "skip"], ["a", "skip"], ["b", "ok"]]
    data = [[stream[:n], k] for n, k in [(3, "a"), (4, "a"), (4, "b"), (5, "a"), (6, "a"), (7, "b"),
            (8, "a"), (9, "b"), (10, "a"), (10, "b"), (11, "a"), (11, "b")]]
    yield ("probe-regression", "审查 change.py 中 probe_before 到 probe_after 的改动。tests.json 用 *args 调用函数，"
           "断言返回值等于 expected。按 id 数值升序只列能在修改前失败且修改后通过的测试 id。",
           *test_rows(probe_before, probe_after, data))
