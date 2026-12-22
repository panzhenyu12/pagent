def quarantined(events):
    states = {}
    for seq, platform, test, status in sorted(events):
        key = platform, test
        if status == "skip":
            continue
        if status == "pass":
            states.pop(key, None)
        else:
            states[key] = states.get(key, 0) + 1
    return sorted(f"{p}:{t}:{n}" for (p, t), n in states.items() if n >= 2)
