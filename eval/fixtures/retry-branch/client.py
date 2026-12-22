def retry_loop(steps, retries, safe, backup):
    lane, left = "primary", retries
    for i, code in enumerate(steps, 1):
        if code == 200:
            return f"{lane}-{i}-ok"
        if code == 404 or (not safe and code != 429):
            return f"{lane}-{i}-stop"
        if code == 503 and backup and lane == "primary":
            lane = "backup"
        elif left:
            left -= 1
        else:
            return f"{lane}-{i}-fail"
    return "pending"
