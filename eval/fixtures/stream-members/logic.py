def subscriptions(events, versions, revoked):
    active = {}
    for seq, stream, worker, build, op in sorted(events):
        if seq in revoked or versions[worker] != build:
            continue
        if op == "join":
            active[worker] = stream, seq
        elif op == "leave" and active.get(worker, (None,))[0] == stream:
            del active[worker]
    return sorted(f"{worker}:{stream}:{n}" for worker, (stream, n) in active.items())
