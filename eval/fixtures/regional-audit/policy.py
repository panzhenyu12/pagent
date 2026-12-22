def gate(events, versions, revoked):
    latest = {}
    for seq, unit, build, region, status in sorted(events):
        if seq not in revoked and build == versions[unit] and status != "wait":
            latest[unit, region] = seq, status
    blocked = []
    for u in versions:
        bad = [r for r in ("eu", "us") if latest.get((u, r), (0, ""))[1] != "ok"]
        if bad:
            blocked.append(u + ":" + "+".join(bad))
    return sorted(blocked)
