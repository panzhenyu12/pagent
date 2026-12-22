def resolve(settings, patches):
    current = dict(settings)
    for seq, key, op, value in sorted(patches):
        if op == "fallback":
            current.setdefault(key, value)
        elif op == "unset":
            current.pop(key, None)
        elif value != "-":
            current[key] = value
    return sorted(k + ":" + v for k, v in current.items())
