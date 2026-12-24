"""Makes large BUILD files smaller, without changing what they declare.

Bonanza rejects BUILD files that are larger than 1 MiB. The converter can
exceed that for projects that have many targets sharing the same headers, or
that download sources while being configured.
"""

import ast
import collections
import os

MAXIMUM_SIZE = 1 << 20
HEADER_EXTENSIONS = (".def", ".h", ".hh", ".hpp", ".hxx", ".inc", ".inl", ".ipp")


def _strings(node):
    """The value of a list of string literals, or None if it is anything else."""
    if isinstance(node, ast.List) and all(
            isinstance(e, ast.Constant) and isinstance(e.value, str) for e in node.elts):
        return [e.value for e in node.elts]
    return None


def _quote(value):
    out = value.replace("\\", "\\\\").replace('"', '\\"').replace("\t", "\\t").replace("\r", "\\r")
    return '"%s"' % out


def _list(values):
    return "[\n%s    ]" % "".join("        %s,\n" % _quote(v) for v in values)


def compact(directory):
    path = os.path.join(directory, "BUILD.bazel")
    if os.path.getsize(path) <= MAXIMUM_SIZE:
        return
    with open(path, encoding="utf-8") as f:
        text = f.read()
    calls = [s.value for s in ast.parse(text).body
             if isinstance(s, ast.Expr) and isinstance(s.value, ast.Call)]

    # Offsets of the AST are in lines and UTF-8 bytes.
    data = text.encode()
    line_starts = [0]
    for line in data.splitlines(keepends=True):
        line_starts.append(line_starts[-1] + len(line))
    begin = lambda node: line_starts[node.lineno - 1] + node.col_offset
    end = lambda node: line_starts[node.end_lineno - 1] + node.end_col_offset
    edits = []

    # Let write_file() with large contents copy a file instead.
    copies = False
    for call in calls:
        arguments = {k.arg: k.value for k in call.keywords}
        content = _strings(arguments.get("content"))
        if (getattr(call.func, "id", "") != "write_file" or content is None
                or sum(map(len, content)) < 4096
                or getattr(arguments.get("newline"), "value", "auto") == "windows"):
            continue
        source = "%s.contents" % arguments["out"].value
        os.makedirs(os.path.dirname(os.path.join(directory, source)), exist_ok=True)
        with open(os.path.join(directory, source), "x", encoding="utf-8", newline="") as f:
            f.write("\n".join(content))
        edits.append((begin(call.func), end(call.func), "copy_file"))
        for keyword in call.keywords:
            if keyword.arg == "content":
                edits.append((begin(keyword), end(keyword), "src = " + _quote(source)))
            elif keyword.arg == "newline":
                edits.append((begin(keyword), end(keyword), "allow_symlink = False"))
        copies = True

    # Move headers that multiple targets have in common to variables. Unlike
    # that of sources, the order of headers has no meaning.
    lists = []
    for call in calls:
        for keyword in call.keywords:
            values = _strings(keyword.value)
            if keyword.arg in ("hdrs", "srcs", "textual_hdrs") and values:
                headers = tuple(v for v in values if v.endswith(HEADER_EXTENSIONS))
                others = [v for v in values if not v.endswith(HEADER_EXTENSIONS)]
                lists.append((keyword.value, headers, others))
    count = collections.Counter(headers for _, headers, _ in lists)
    names = {}
    for node, headers, others in lists:
        if len(headers) >= 20 and count[headers] > 1:
            name = names.setdefault(headers, "_HEADERS_%d" % len(names))
            edits.append((begin(node), end(node), "%s + %s" % (_list(others), name) if others else name))

    # Variables have to follow load() and package().
    prologue = [c for c in calls if getattr(c.func, "id", "") in ("load", "package")]
    inserted = "".join("\n\n%s = %s" % (name, _list(headers)) for headers, name in names.items())
    edits.append((end(prologue[-1]), end(prologue[-1]), inserted))
    if copies:
        load = 'load("@bazel_skylib//rules:copy_file.bzl", "copy_file")\n'
        edits.append((begin(prologue[0]), begin(prologue[0]), load))

    out, position = [], 0
    for start, stop, replacement in sorted(edits, key=lambda e: e[:2]):
        out += [data[position:start], replacement.encode()]
        position = stop
    out.append(data[position:])
    with open(path, "wb") as f:
        f.write(b"".join(out))
