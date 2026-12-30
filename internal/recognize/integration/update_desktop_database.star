# Integrates: update-desktop-database

def integrate(cmd):
    parsed = options(cmd.args, ["q=quiet", "v=verbose"])
    if parsed == None:
        return None
    directories = parsed.others or [
        d.rstrip("/") + "/applications"
        for d in (cmd.environment.get("XDG_DATA_DIRS") or "/usr/local/share:/usr/share").split(":")
    ]
    existing = [d for d in directories if cmd.glob(d)]
    if not existing:
        return None
    return creates(
        files = [d + "/mimeinfo.cache" for d in existing],
        reads = [d + "/**/*.desktop" for d in directories],
    )
