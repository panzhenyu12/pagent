def canary_gate(events, manifest):
    verified = set()
    for seq, service, build, event in sorted(events):
        if manifest[service] != build:
            continue
        if event in ("deploy", "rollback", "smoke-fail"):
            verified.discard(service)
        if event == "smoke-pass":
            verified.add(service)
    return verified
