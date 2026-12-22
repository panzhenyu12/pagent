def retries(events):
    attempts = {}
    for seq, queue, request, status in sorted(events):
        key = queue, request
        if status == "start":
            attempts[key] = []
        elif key in attempts:
            if status == "done":
                del attempts[key]
            elif status != "cached":
                attempts[key].append(seq)
    return sorted(f"{q}:{r}:{s[-1]}" for (q, r), s in attempts.items() if s)
