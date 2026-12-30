# Integrates: glib-compile-schemas

_KNOWN = [
    "targetdir:",
    "strict",
]

def integrate(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or len(parsed.others) != 1:
        return None
    directory = parsed.others[0]

    # Without any, it removes the output.
    if not cmd.glob(directory + "/*.gschema.xml"):
        return None
    return creates(
        files = [parsed.options.get("targetdir", [directory])[-1] + "/gschemas.compiled"],
        reads = [directory + "/*" + suffix for suffix in [".enums.xml", ".gschema.override", ".gschema.xml"]],
    )
