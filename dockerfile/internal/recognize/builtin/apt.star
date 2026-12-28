"""Packages of Debian and Ubuntu, which get pinned and downloaded in advance."""

_FLAGS = ["--yes", "--assume-yes", "--quiet", "--no-install-suggests", "--fix-missing"]

def _is_flag(arg):
    # Such as -y or -yqq.
    return arg in _FLAGS or arg.startswith("-") and len(arg) > 1 and not arg.strip("-").strip("yq") and not arg.startswith("--")

def _apt(args):
    """Returns the operation, packages, and whether to leave out recommended ones."""
    if args[0] not in ["apt", "apt-get"]:
        return None
    recommends, words = True, []
    for arg in args[1:]:
        if arg == "--no-install-recommends":
            recommends = False
        elif arg.startswith("-"):
            if not _is_flag(arg):
                return None
        else:
            words.append(arg)
    return (words[0], words[1:], recommends) if words else None

def _is_package(name):
    # Optionally with a version.
    for character in "-+.=:~*".elems():
        name = name.replace(character, "")
    return name.isalnum()

def _is_cleanup(args):
    apt = _apt(args)
    if apt:
        # Only packages that are needed get installed, so none can be removed.
        return apt[0] in ["autoclean", "autoremove", "clean"] and not apt[1]
    return args[0] == "rm" and all([
        a.startswith("-") or a.startswith("/var/lib/apt/lists") or a.startswith("/var/cache/apt")
        for a in args[1:]
    ])

def recognize(commands):
    count, packages, recommends, upgrade = 0, [], False, False
    for args in commands:
        apt = _apt(args)
        if apt and apt[0] == "install" and all([_is_package(p) for p in apt[1]]):
            packages += apt[1]
            recommends = recommends or apt[2]
        elif apt and apt[0] in ["dist-upgrade", "full-upgrade", "upgrade"] and not apt[1]:
            upgrade = True
        elif not (apt and apt[0] == "update" and not apt[1]) and not ((packages or upgrade) and _is_cleanup(args)):
            break
        count += 1
    if not packages and not upgrade:
        return None
    return {"kind": "apt", "commands": count, "packages": packages, "recommends": recommends, "upgrade": upgrade}
