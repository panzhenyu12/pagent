def probe_before(attempts, key):
    return any(k == key and action == "ok" for k, action in attempts)

def probe_after(attempts, key):
    last = None
    for k, action in attempts:
        if k == key and action != "skip":
            last = action
    return last == "ok"
