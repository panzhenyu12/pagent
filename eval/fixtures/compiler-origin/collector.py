def compile_job(events):
    jobs = {}
    for seq, package, attempt, status in sorted(events):
        key = package, attempt
        if status == "begin":
            jobs[key] = []
        elif key in jobs:
            if status == "exit0":
                del jobs[key]
            elif status in ("syntax", "missing", "types"):
                jobs[key].append((seq, status))
    return {key: failures[0] for key, failures in jobs.items() if failures}
