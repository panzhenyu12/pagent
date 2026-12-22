def P(code, timed_out, target, tested):
    return not timed_out and code == 0 and target == tested

def Q(code, timed_out, target, tested):
    return not (timed_out or code or target != tested)

def R(code, timed_out, target, tested):
    return code == 0 and (not timed_out or target == tested)

def S(code, timed_out, target, tested):
    return (code, timed_out, tested) == (0, False, target)

def T(code, timed_out, target, tested):
    if timed_out or tested != target or code is None:
        return False
    return not code

def U(code, timed_out, target, tested):
    return code == 0 and not timed_out and tested >= target

def V(code, timed_out, target, tested):
    if code or target != tested:
        return False
    return timed_out is False and code is not None
