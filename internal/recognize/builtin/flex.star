# Stands in for: flex, lex

_KNOWN = [
    "o:=outfile:",
    "header-file:",
    "P:=prefix:",
    "t=stdout",
    "C::",
    "S:=skel:",
    "D:",
    "yylineno",
    "bison-bridge",
    "bison-locations",
    "reentrant",
    "noyywrap",
    "yywrap",
    "nounistd",
    "nounput",
    "noinput",
    "noline=L",
    "nodefault=s",
    "case-insensitive=i",
    "interactive=I",
    "batch=B",
    "fast=F",
    "full=f",
    "7bit=7",
    "8bit=8",
    "debug=d",
    "lex-compat=l",
    "posix-compat=X",
    "perf-report=p",
    "verbose=v",
    "nowarn=w",
]

def stand_in(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or not parsed.others:
        return None
    given = parsed.options
    prefix = given["P"][-1] if "P" in given else ""
    for source in parsed.others:
        text = cmd.contents(source)
        if text == None or not source.endswith(".l"):
            return None
        for line in text.split("\n"):
            if not line.startswith("%option"):
                continue

            # Quoted values can have spaces, so look for names instead.
            if any([name in line for name in ["c++", "outfile", "header-file", "yyclass", "tables-file", "main"]]):
                return None
            if "prefix" in line and not prefix:
                quoted = line[line.find("prefix"):].split('"')
                if len(quoted) < 3:
                    return None
                prefix = quoted[1]
    files = given.get("header-file", [])[-1:]
    if "t" in given:
        return writes(files = files, stdout = True, inputs = parsed.others)
    code = given["o"][-1] if "o" in given else "lex.%s.c" % (prefix or "yy")
    return writes(files = [code] + files, inputs = parsed.others)
