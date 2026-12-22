def select_backend(global_conf, repo, env, args):
    conf = {**global_conf, **repo}
    if env.get("route"):
        conf["route"] = env["route"]
    conf.update({k: v for k, v in args.items() if v is not None})
    if conf.get("offline") or env.get("ci") and not conf.get("live"):
        return "local"
    if conf.get("route") == "auto":
        return "relay" if conf["region"] == "west" else "origin"
    return conf.get("route") or "disabled"
