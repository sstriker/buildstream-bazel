# Stands in for: bison, yacc

_KNOWN = [
    "o:=output:=output-file:",
    "d",
    "defines::=header::=H::",
    "b:=file-prefix:",
    "y=yacc",
    "v=verbose",
    "p:=name-prefix:",
    "D:=define:",
    "F:=force-define:",
    "W::=warnings::",
    "f::=feature::",
    "l=no-lines",
    "t=debug",
    "k=token-table",
    "locations",
    "color::",
    "r:=report:",
    "report-file:",
]

# What a grammar can have that changes the names of the files.
_OTHER_NAMES = ["%file-prefix", "%language", "%output", "%skeleton"]

_HEADERS = {".c": ".h", ".cc": ".hh", ".cpp": ".hpp", ".cxx": ".hxx", ".C": ".H"}

def _directives(text):
    return [line.strip().split(" ")[0].split("\t")[0] for line in text.split("\n") if line.strip().startswith("%")]

def stand_in(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or len(parsed.others) != 1:
        return None
    given, grammar = parsed.options, parsed.others[0]
    text = cmd.contents(grammar)
    if text == None or not grammar.endswith(".y"):
        return None
    directives = _directives(text)
    if any([d.startswith(o) for d in directives for o in _OTHER_NAMES]):
        return None
    if "api.location.file" in text:
        return None
    if any([d.startswith("skeleton") or d.startswith("api.location.file") for d in given.get("D", []) + given.get("F", [])]):
        return None

    base = grammar.rsplit("/", 1)[-1][:-len(".y")]
    if "o" in given:
        code = given["o"][-1]
        dot = code.rfind(".")
        extension = code[dot:] if dot > code.rfind("/") else ""
        if extension not in _HEADERS:
            return None
        stem = code[:dot]
        header = stem + _HEADERS[extension]
    else:
        yacc = "y" in given or cmd.driver == "yacc"
        stem = given["b"][-1] + ".tab" if "b" in given else "y.tab" if yacc else base + ".tab"
        code, header = stem + ".c", stem + ".h"

    files = [code]
    for line in text.split("\n"):
        line = line.strip()
        if (line.startswith("%defines") or line.startswith("%header")) and '"' in line:
            return None
    if "d" in given or "defines" in given or "%defines" in directives or "%header" in directives:
        header = ([f for f in given.get("defines", []) if f] or [header])[-1]
        files.append(header)
    if "v" in given or "r" in given or "%verbose" in directives:
        report = stem[:-len(".tab")] if stem.endswith(".tab") and "o" not in given else stem
        files.append(given["report-file"][-1] if "report-file" in given else report + ".output")

    # Since version 3.4, the code includes the header instead of having the same.
    return writes(files = files, inputs = [grammar], includes = [header.rsplit("/", 1)[-1]] if len(files) > 1 else [])
