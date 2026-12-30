# Stands in for: help2man
#
# It runs the program that it documents, which has to be compiled first.

_KNOWN = [
    "o:=output:",
    "n:=name:",
    "s:=section:",
    "m:=manual:",
    "S:=source:",
    "L:=locale:",
    "i:=include:",
    "I:=opt-include:",
    "p:=info-page:",
    "N=no-info",
    "l=libtool",
    "h:=help-option:",
    "v:=version-option:",
    "version-string:",
    "no-discard-stderr",
]

def stand_in(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or len(parsed.others) != 1:
        return None
    output = parsed.options.get("o", [])[-1:]
    return writes(files = output, stdout = not output)
