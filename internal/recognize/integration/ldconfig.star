# Integrates: ldconfig

_CONFIGURATION = "/etc/ld.so.conf"
_DEFAULT = ["/lib", "/lib64", "/usr/lib", "/usr/lib64"]

def _directories(cmd):
    """Returns what is configured, with the patterns of the files that this is in."""
    result, patterns, included = [], [_CONFIGURATION], [_CONFIGURATION]

    # Files can include others. Starlark has no loop without a limit.
    for _ in range(5):
        following = []
        for path in included:
            for line in (cmd.contents(path) or "").split("\n"):
                line = line.split("#")[0].strip()
                if line.startswith("include "):
                    for pattern in line[len("include "):].split():
                        pattern = pattern if pattern.startswith("/") else "/etc/" + pattern
                        patterns.append(pattern)
                        following.extend(cmd.glob(pattern))
                elif line.startswith("hwcap "):
                    continue
                elif line:
                    result.append(line.split("=")[0].rstrip("/"))
        included = following
    return (None if included else result), patterns

def _default(cmd):
    """Returns the directories that it uses without configuration."""

    # Its own can be another one. That is where glibc installs itself.
    return _DEFAULT + [
        path[:-len("/libc.so.6")]
        for directory in _DEFAULT
        for path in cmd.glob(directory + "/*/libc.so.6")
    ]

def integrate(cmd):
    parsed = options(cmd.args, ["X", "v=verbose"])
    if parsed == None or parsed.others:
        return None
    directories, patterns = _directories(cmd)
    if directories == None:
        return None

    # It would also create symlinks for the names that libraries have, but these are
    # part of what installs them.
    return creates(
        files = ["/etc/ld.so.cache"],
        reads = patterns + [
            directory + pattern
            for directory in _default(cmd) + directories
            for pattern in ["/*.so*", "/glibc-hwcaps/**"]
        ],
    )
