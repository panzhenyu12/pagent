def merge_gate(events, heads):
    latest = {}
    for seq, pr, sha, suite, result in sorted(events):
        if heads[pr] == sha and result != "skip":
            latest[pr, suite] = result
    return {p: [s for s in ("api", "ui") if latest.get((p, s)) != "pass"] for p in heads}
