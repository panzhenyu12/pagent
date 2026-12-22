def cache_before(entries, file, rev):
    return next((v for f, r, v in reversed(entries) if f == file), None)

def cache_after(entries, file, rev):
    return next((v for f, r, v in reversed(entries) if f == file and r == rev), None)
