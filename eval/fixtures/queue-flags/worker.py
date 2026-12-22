def dispatch(route, env, flag, reason):
    mode = flag if flag is not None else env.get("mode", route["mode"])
    if mode == "off":
        return "skip"
    if mode == "strict" and reason != "temporary":
        return "reject"
    if reason in route["retry"]:
        return "retry"
    return "queue" if env.get("async") else "abort"
