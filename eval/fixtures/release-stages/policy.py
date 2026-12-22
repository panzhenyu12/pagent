def rollout(events, versions, revoked):
    stages = {}
    for seq, unit, build, stage, result in sorted(events):
        if build != versions[unit] or seq in revoked:
            continue
        if result == "fail":
            stages.pop(unit, None)
        elif stage == "smoke" or stages.get(unit) == "smoke":
            stages[unit] = stage
    return sorted(u for u in versions if stages.get(u) == "canary")
