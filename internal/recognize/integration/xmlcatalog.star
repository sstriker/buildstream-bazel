# Integrates: xmlcatalog

# How many arguments follow, of which the last is the catalog.
_ACTIONS = {"--add": 4, "--create": 1, "--del": 2}

def integrate(cmd):
    # Without this option, it writes the result to its standard output.
    if cmd.args[:1] != ["--noout"] or len(cmd.args) < 2 or _ACTIONS.get(cmd.args[1]) != len(cmd.args) - 2:
        return None
    catalog = cmd.args[-1]
    return creates(files = [catalog], reads = [catalog])
