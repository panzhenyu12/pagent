def incident(events):
    open_cases = {}
    for seq, pod, job, action in sorted(events):
        key = pod, job
        if action in ("panic", "oom", "timeout"):
            open_cases.setdefault(key, (seq, action))
        elif action == "ack":
            open_cases.pop(key, None)
    return sorted(f"{p}:{j}:{t}:{a}" for (p, j), (t, a) in open_cases.items())
