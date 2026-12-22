def retry_queue(events, versions, revoked):
    pending = {}
    for seq, request, region, build, event in sorted(events):
        if versions[region] != build or seq in revoked:
            continue
        key = region, request
        if event == "start":
            pending[key] = []
        elif key in pending:
            if event == "ok":
                del pending[key]
            elif event == "error":
                pending[key].append(seq)
    return sorted(f"{req}:{reg}:{s[0]}" for (reg, req), s in pending.items() if s)
