# Integrates: fc-cache

_CONFIGURATION = "/etc/fonts/fonts.conf"

def _values(text, element):
    return [
        part[:part.find("<")].strip()
        for part in text.split("<%s>" % element)[1:]
        if part.strip().startswith("/")
    ]

def integrate(cmd):
    parsed = options(cmd.args, ["f=force", "r=really-force", "s=system-only", "v=verbose"])

    # Without the option for just those of the system, it also has a directory for each user.
    if parsed == None or "s" not in parsed.options or cmd.environment.get("FONTCONFIG_FILE"):
        return None
    text = cmd.contents(_CONFIGURATION) or ""
    caches = _values(text, "cachedir")
    if not caches:
        return None

    # The names of files depend on the version. Programs that don't find any
    # look at the fonts themselves.
    return creates(
        directories = caches[:1],
        reads = ["/etc/fonts/**"] + [
            directory + "/**"
            for directory in parsed.others or _values(text, "dir")
        ],
    )
