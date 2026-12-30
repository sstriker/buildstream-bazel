# Integrates: gio-querymodules, gio-querymodules-64

def integrate(cmd):
    if not cmd.args or any([a.startswith("-") for a in cmd.args]):
        return None
    directories = [d for d in cmd.args if cmd.glob(d + "/lib*.so")]
    if not directories:
        return None

    # It loads these, to tell what they provide.
    return creates(
        files = [d + "/giomodule.cache" for d in directories],
        loads = [d + "/lib*.so" for d in cmd.args],
        reads = [d + "/lib*.so" for d in cmd.args],
    )
