# Integrates: trust, p11-kit

_KNOWN = [
    "comment",
    "filter:",
    "format:",
    "overwrite",
    "purpose:",
]

def _paths(cmd):
    """Where p11-kit has been configured to look for certificates."""
    for pattern in ["/usr/lib/pkgconfig/p11-kit-1.pc", "/usr/lib/*/pkgconfig/p11-kit-1.pc", "/usr/share/pkgconfig/p11-kit-1.pc"]:
        for path in cmd.glob(pattern):
            for line in (cmd.contents(path) or "").split("\n"):
                if line.startswith("p11_trust_paths="):
                    return line[len("p11_trust_paths="):].split(":")
    return None

def integrate(cmd):
    if cmd.args[:1] != ["extract"]:
        return None
    parsed = options(cmd.args[1:], _KNOWN)
    paths = _paths(cmd)
    if parsed == None or not paths or len(parsed.others) != 1 or "format" not in parsed.options:
        return None
    reads = [path + suffix for path in paths for suffix in ["", "/**"]]

    # Those are for looking up a certificate, by the hash of its name. OpenSSL
    # does this after it read a file with all of them.
    if "directory" in parsed.options["format"][-1]:
        return creates(directories = parsed.others, reads = reads)
    return creates(files = parsed.others, reads = reads)
