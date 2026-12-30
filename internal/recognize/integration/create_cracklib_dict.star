# Integrates: create-cracklib-dict

def integrate(cmd):
    parsed = options(cmd.args, ["o:=output:"])
    if parsed == None or not parsed.others or "o" not in parsed.options:
        return None
    return creates(
        files = [parsed.options["o"][-1] + suffix for suffix in [".hwm", ".pwd", ".pwi"]],
        reads = parsed.others,
    )
