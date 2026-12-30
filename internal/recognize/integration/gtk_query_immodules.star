# Integrates: gtk-query-immodules-2.0, gtk-query-immodules-3.0

def integrate(cmd):
    if cmd.args != ["--update-cache"]:
        return None

    # The program has the path compiled in.
    version = cmd.driver.split("-")[-1]
    found = [
        d
        for pattern in ["/usr/lib/gtk-%s/*/immodules", "/usr/lib/*/gtk-%s/*/immodules"]
        for d in cmd.glob(pattern % version)
    ]
    if len(found) != 1:
        return None

    # It loads these, to tell what they provide.
    return creates(files = [found[0] + ".cache"], reads = [found[0] + "/*.so"])
