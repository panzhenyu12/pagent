def fallback(events, versions, revoked):
    routes = {}
    for seq, host, service, build, action in sorted(events):
        if seq in revoked or build != versions[service]:
            continue
        if action == "enable":
            routes.setdefault(service, []).append((host, seq))
        elif action == "disable" and service in routes:
            routes[service] = [r for r in routes[service] if r[0] != host]
    return sorted(f"{v[0][0]}:{k}:{v[0][1]}" for k, v in routes.items() if v)
