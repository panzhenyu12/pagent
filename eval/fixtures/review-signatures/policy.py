def attest(events, versions, revoked):
    approved = set()
    for seq, unit, build, actor, action in sorted(events):
        if seq in revoked or build != versions[unit]:
            continue
        if action == "sign":
            approved.add((unit, actor))
        elif action == "retract":
            approved.discard((unit, actor))
    return sorted(u for u in versions if sum(x == u for x, _ in approved) >= 2)
