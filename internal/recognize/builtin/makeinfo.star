# Stands in for: makeinfo, texi2any

_KNOWN = [
    "o:=output:",
    "I:",
    "P:",
    "D:",
    "U:",
    "force",
    "no-split",
    "no-warn",
    "no-validate",
    "no-number-sections",
    "number-sections",
    "enable-encoding",
    "disable-encoding",
    "error-limit:=e:",
    "fill-column:=f:",
    "footnote-style:=s:",
    "paragraph-indent:=p:",
    "split-size:",
    "plaintext",
]

def stand_in(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or len(parsed.others) != 1:
        return None
    if "o" in parsed.options:
        output = parsed.options["o"][-1]
    else:
        text = cmd.contents(parsed.others[0])
        names = [line.split(" ", 1)[1].strip() for line in (text or "").split("\n") if line.startswith("@setfilename ")]
        if not names or "plaintext" in parsed.options:
            return None
        output = names[0]
    if output == "-" or output.endswith("/"):
        return None

    # Large ones get split into several files, which only programs that show them look for.
    return writes(files = [output])
