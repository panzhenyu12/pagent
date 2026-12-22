def handles(events, versions, revoked):
    handles = {}
    for seq, handle, client, build, op in sorted(events):
        if build != versions[client] or seq in revoked:
            continue
        if op == "open":
            handles[client] = handle, seq
        if op == "close" and handles.get(client, (None,))[0] == handle:
            del handles[client]
    return sorted(f"{v[0]}:{k}:{v[1]}" for k, v in handles.items())
