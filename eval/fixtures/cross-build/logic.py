def red_builds(events, versions, revoked):
    last = {}
    for seq, package, arch, build, result in sorted(events):
        if seq not in revoked and result != "skip" and versions[package] == build:
            last[package, arch] = seq, result
    return sorted(f"{arch}:{pkg}:{n}" for (pkg, arch), (n, status) in last.items() if status == "fail")
