def publish(events, versions, revoked):
    checks = {}
    for seq, unit, build, suite, verdict in sorted(events):
        if build == versions[unit] and verdict != "skip" and seq not in revoked:
            checks[unit, suite] = verdict
    return sorted(u for u in versions if all(checks.get((u, s)) == "pass" for s in ("lint", "unit")))
