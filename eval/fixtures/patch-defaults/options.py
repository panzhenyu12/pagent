def A(value, default):
    return value or default

def B(value, default):
    return default if value in (None, "") else value

def C(value, default):
    return default if value is None else value

def D(value, default):
    return value if value != None else default

def E(value, default):
    return value if value or value == 0 else default

def F(value, default):
    return value if value is not None else default

def G(value, default):
    return default if not value and value is not False else value

def H(value, default):
    return {True: default, False: value}[value is None]
