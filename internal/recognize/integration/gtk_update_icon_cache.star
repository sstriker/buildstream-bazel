# Integrates: gtk-update-icon-cache, gtk4-update-icon-cache

_KNOWN = [
    "f=force",
    "t=ignore-theme-index",
    "i=index-only",
    "include-image-data",
    "q=quiet",
]

def integrate(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or len(parsed.others) != 1:
        return None
    directory = parsed.others[0]
    if not cmd.glob(directory + "/index.theme") and "t" not in parsed.options:
        return None
    return creates(files = [directory + "/icon-theme.cache"], reads = [directory + "/**"])
