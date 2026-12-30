# Integrates: install-info

def integrate(cmd):
    parsed = options(cmd.args, ["d:=dir-file:", "info-dir:", "i:=info-file:", "quiet"])
    if parsed == None or "i" in parsed.options:
        return None
    directory = parsed.options.get("info-dir", [])[-1:]
    output = parsed.options.get("d", [])[-1:] or [d + "/dir" for d in directory]
    if len(output) != 1 or len(parsed.others) != 1 or not cmd.glob(parsed.others[0]):
        return None
    return creates(files = output, reads = output + parsed.others)
