"""Packages of Debian and Ubuntu, which get pinned and downloaded in advance."""

_FLAGS = ["-y", "--yes", "--assume-yes", "-q", "-qq", "--quiet", "--no-install-suggests"]

def _apt(args):
    """Returns the operation, packages, and whether to leave out recommended ones."""
    if args[0] not in ["apt", "apt-get"]:
        return None
    recommends, words = True, []
    for arg in args[1:]:
        if arg == "--no-install-recommends":
            recommends = False
        elif arg.startswith("-"):
            if arg not in _FLAGS:
                return None
        else:
            words.append(arg)
    return (words[0], words[1:], recommends) if words else None

def _is_cleanup(args):
    if args[0] in ["apt", "apt-get"]:
        return args[1:] in [["clean"], ["autoclean"], ["-y", "clean"]]
    return args[0] == "rm" and all([
        a.startswith("-") or a.startswith("/var/lib/apt/lists") or a.startswith("/var/cache/apt")
        for a in args[1:]
    ])

def recognize(commands):
    count, packages, recommends = 0, [], False
    for args in commands:
        apt = _apt(args)
        if apt and apt[0] == "install" and all([p.replace("-", "").replace("+", "").replace(".", "").isalnum() for p in apt[1]]):
            packages += apt[1]
            recommends = recommends or apt[2]
        elif not (apt and apt[0] == "update" and not apt[1]) and not (packages and _is_cleanup(args)):
            break
        count += 1
    if not packages:
        return None
    return {"kind": "apt", "commands": count, "packages": packages, "recommends": recommends}
