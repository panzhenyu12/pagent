def tests(events, versions, revoked):
    failures = {}
    for seq, suite, target, build, state in sorted(events):
        if build != versions[target] or seq in revoked:
            continue
        if state == "reset":
            failures.pop(target, None)
        elif state == "red":
            failures[target] = suite, seq
        elif state == "green" and failures.get(target, (None,))[0] == suite:
            del failures[target]
    return sorted(f"{target}:{suite}:{n}" for target, (suite, n) in failures.items())
