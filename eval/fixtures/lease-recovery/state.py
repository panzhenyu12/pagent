def locks(events):
    held = {}
    for seq, shard, owner, op in sorted(events):
        if op == "acquire":
            held.setdefault(shard, (owner, seq))
        elif op == "steal":
            held[shard] = owner, seq
        elif op == "release" and held.get(shard, (None,))[0] == owner:
            del held[shard]
    return sorted(f"{s}:{o}:{n}" for s, (o, n) in held.items())
