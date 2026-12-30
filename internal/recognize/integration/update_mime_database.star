# Integrates: update-mime-database

_FILES = [
    "XMLnamespaces",
    "aliases",
    "generic-icons",
    "globs",
    "globs2",
    "icons",
    "magic",
    "mime.cache",
    "subclasses",
    "treemagic",
    "types",
    "version",
]

def integrate(cmd):
    parsed = options(cmd.args, ["V", "n"])
    if parsed == None or len(parsed.others) != 1:
        return None

    # With this option, it may have nothing to do.
    if parsed.options:
        return None
    directory = parsed.others[0]
    packages = cmd.glob(directory + "/packages/*.xml")
    if not packages:
        return None
    files = {name: None for name in _FILES}

    # There also is a file for each type.
    for package in packages:
        for text in (cmd.contents(package) or "").split("<mime-type")[1:]:
            attribute = text[:text.find(">")].split('type="')
            if len(attribute) == 2 and '"' in attribute[1]:
                files[attribute[1][:attribute[1].find('"')] + ".xml"] = None
    return creates(
        files = [directory + "/" + name for name in files],
        reads = [directory + "/packages/*.xml"],
    )
