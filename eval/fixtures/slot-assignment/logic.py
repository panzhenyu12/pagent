def assignments(events, versions, revoked):
    owners = {}
    for seq, client, slot, build, op in sorted(events):
        if build != versions[slot] or seq in revoked:
            continue
        if op == "claim":
            owners.setdefault(slot, (client, seq))
        elif op == "move":
            owners[slot] = client, seq
        elif op == "drop" and owners.get(slot, (None,))[0] == client:
            del owners[slot]
    return sorted(f"{slot}:{who}:{n}" for slot, (who, n) in owners.items())
