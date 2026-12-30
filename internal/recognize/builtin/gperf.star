# Stands in for: gperf

_KNOWN = [
    "output-file:",
    "e:=delimiters:",
    "t=struct-type",
    "ignore-case",
    "L:=language:",
    "K:=slot-name:",
    "F:=initializer-suffix:",
    "H:=hash-function-name:",
    "N:=lookup-function-name:",
    "Z:=class-name:",
    "7=seven-bit",
    "l=compare-lengths",
    "c=compare-strncmp",
    "C=readonly-tables",
    "E=enum",
    "I=includes",
    "G=global-table",
    "P=pic",
    "Q:=string-pool-name:",
    "null-strings",
    "constants-prefix:",
    "W:=word-array-name:",
    "length-table-name:",
    "S:=switch:",
    "T=omit-struct-type",
    "k:=key-positions:",
    "D=duplicates",
    "m:=multiple-iterations:",
    "i:=initial-asso:",
    "j:=jump:",
    "n=no-strlen",
    "o",
    "r=random",
    "s:=size-multiple:",
]

def stand_in(cmd):
    parsed = options(cmd.args, _KNOWN)
    if parsed == None or len(parsed.others) != 1 or cmd.contents(parsed.others[0]) == None:
        return None
    output = parsed.options.get("output-file", [])[-1:]
    if any(["%output-file" in line or "%define output-file" in line for line in cmd.contents(parsed.others[0]).split("\n")]):
        return None
    return writes(files = output, stdout = not output, inputs = parsed.others)
