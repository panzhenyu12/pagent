def revoked_signals(events, versions, revoked):
    missing = {}
    for seq, zone, node, build, event in sorted(events):
        if versions[node] != build or seq in revoked:
            continue
        key = node, zone
        if event == "miss":
            missing.setdefault(key, seq)
        if event == "pong":
            missing.pop(key, None)
    return sorted(f"{node}:{zone}:{n}" for (node, zone), n in missing.items())
