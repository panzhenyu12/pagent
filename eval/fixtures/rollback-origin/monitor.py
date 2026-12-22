def rollback(events):
    failed, active = {}, {}
    for seq, service, version, op in sorted(events):
        key = service, version
        if op == "start":
            active[service] = version
        elif active.get(service) == version:
            if op == "verified":
                failed.pop(key, None)
            elif op in ("schema", "migration", "crash"):
                failed.setdefault(key, (seq, op))
    return {key: value for key, value in failed.items() if active[key[0]] == key[1]}
