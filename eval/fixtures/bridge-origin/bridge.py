def bridge(events):
    pending = {}
    for seq, channel, request, op in sorted(events):
        key = channel, request
        if op in ("decode", "deadline", "oversize"):
            pending.setdefault(key, (seq, op))
        elif op == "delivered":
            pending.pop(key, None)
        # Reconnect, wrap and queue do not complete a request.
    return pending
