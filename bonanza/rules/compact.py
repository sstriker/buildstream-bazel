"""Makes large BUILD files smaller, without changing what they declare.

Bonanza rejects BUILD files that are larger than 1 MiB. The converter can
exceed that for projects that have many targets sharing the same headers, or
that download sources while being configured.
"""

import ast
import collections
import os
import re

MAXIMUM_SIZE = 1 << 20
MAXIMUM_FUNCTION_SIZE = 1 << 18
# What .bzl files have as well. They have anything else as part of native.
UNIVERSAL = {"Label", "all", "any", "dict", "len", "list", "range", "select", "sorted", "str", "tuple"}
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


class Source:
    """A BUILD file that gets edited."""

    def __init__(self, path):
        self.path = path
        with open(path, encoding="utf-8") as f:
            text = f.read()
        statements = ast.parse(text).body
        self.calls = [s.value for s in statements if isinstance(s, ast.Expr) and isinstance(s.value, ast.Call)]
        self.variables = {t.id for s in statements if isinstance(s, ast.Assign) for t in s.targets}
        # Offsets of the AST are in lines and UTF-8 bytes.
        self.data = text.encode()
        self.line_starts = [0]
        for line in self.data.splitlines(keepends=True):
            self.line_starts.append(self.line_starts[-1] + len(line))
        self.edits = []

    def begin(self, node):
        return self.line_starts[node.lineno - 1] + node.col_offset

    def end(self, node):
        return self.line_starts[node.end_lineno - 1] + node.end_col_offset

    def replace(self, node, replacement):
        self.edits.append((self.begin(node), self.end(node), replacement))

    def text(self, node):
        return self.data[self.begin(node):self.end(node)].decode()

    def write(self):
        out, position = [], 0
        for start, stop, replacement in sorted(self.edits, key=lambda e: e[:2]):
            out += [self.data[position:start], replacement.encode()]
            position = stop
        out.append(self.data[position:])
        with open(self.path, "wb") as f:
            f.write(b"".join(out))


def compact(directory):
    """Reduces the size of a package's BUILD file if it exceeds the limit."""
    path = os.path.join(directory, "BUILD.bazel")
    for step in (share, outline, move_targets):
        if os.path.getsize(path) > MAXIMUM_SIZE:
            step(directory, Source(path))


def outline(directory, source):
    """Moves long and repeated lists to .bzl files, none of which are too large."""
    lists = [(n, tuple(_strings(n) or ())) for call in source.calls for n in ast.walk(call)]
    # GCC has over a thousand targets that repeat short lists, such as flags.
    count = collections.Counter(values for _, values in lists)
    names, files = {}, []
    for node, values in lists:
        if len(values) >= 10 or len(values) > 1 and count[values] > 1:
            if values not in names:
                names[values] = "LIST_%d" % len(names)
                definition = "%s = %s\n" % (names[values], _list(values))
                if not files or files[-1][1] + len(definition.encode()) > MAXIMUM_SIZE:
                    files.append([[], 0, []])
                files[-1][0].append(definition)
                files[-1][1] += len(definition.encode())
                files[-1][2].append(names[values])
            source.replace(node, names[values])
    loads = ""
    for i, (definitions, _, symbols) in enumerate(files):
        name = "lists_%d.bzl" % i
        with open(os.path.join(directory, name), "x", encoding="utf-8") as f:
            f.writelines(definitions)
        loads += "load(%s)\n" % ", ".join(map(_quote, [":" + name] + symbols))
    start = source.begin(source.calls[0])
    source.edits.append((start, start, loads))
    source.write()


def share(directory, source):
    """Shares lists of headers, and copies large files instead of writing them."""
    calls = source.calls
    # Let write_file() with large contents copy a file instead.
    copies = False
    for call in calls:
        arguments = {k.arg: k.value for k in call.keywords}
        content = _strings(arguments.get("content"))
        if (getattr(call.func, "id", "") != "write_file" or content is None
                or sum(map(len, content)) < 4096
                or getattr(arguments.get("newline"), "value", "auto") == "windows"):
            continue
        contents = "%s.contents" % arguments["out"].value
        os.makedirs(os.path.dirname(os.path.join(directory, contents)), exist_ok=True)
        with open(os.path.join(directory, contents), "x", encoding="utf-8", newline="") as f:
            f.write("\n".join(content))
        source.replace(call.func, "copy_file")
        for keyword in call.keywords:
            if keyword.arg == "content":
                source.replace(keyword, "src = " + _quote(contents))
            elif keyword.arg == "newline":
                source.replace(keyword, "allow_symlink = False")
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
            source.replace(node, "%s + %s" % (_list(others), name) if others else name)

    # Variables have to follow load() and package().
    prologue = [c for c in calls if getattr(c.func, "id", "") in ("load", "package")]
    inserted = "".join("\n\n%s = %s" % (name, _list(headers)) for headers, name in names.items())
    position = source.end(prologue[-1])
    source.edits.append((position, position, inserted))
    if copies:
        load = 'load("@bazel_skylib//rules:copy_file.bzl", "copy_file")\n'
        position = source.begin(prologue[0])
        source.edits.append((position, position, load))
    source.write()


def move_targets(directory, source):
    """Moves targets to functions in .bzl files, which may be larger.

    Linux has thousands of targets that don't have much in common.
    """
    loads = [c for c in source.calls if getattr(c.func, "id", "") == "load"]
    loaded = {k.arg or k.value.value for c in loads for k in c.keywords} | {a.value for c in loads for a in c.args[1:]}
    functions, size = [], MAXIMUM_FUNCTION_SIZE
    for call in source.calls:
        if getattr(call.func, "id", "") in ("", "load", "package") or not any(k.arg == "name" for k in call.keywords):
            continue
        nodes = list(ast.walk(call))
        names = [n for n in nodes if isinstance(n, ast.Name) and n.id not in loaded | UNIVERSAL]
        if any(n.id in source.variables for n in names) or any(isinstance(n, ast.comprehension) for n in nodes):
            continue
        text, start = source.text(call).encode(), source.begin(call)
        for offset in sorted((source.begin(n) - start for n in names), reverse=True):
            text = text[:offset] + b"native." + text[offset:]
        if size + len(text) > MAXIMUM_FUNCTION_SIZE:
            functions.append([])
            size = 0
        functions[-1].append("    %s\n" % text.decode())
        size += len(text)
        source.replace(call, "")
    imports = "".join(source.text(c) + "\n" for c in loads)
    for i, calls in enumerate(functions):
        with open(os.path.join(directory, "targets_%d.bzl" % i), "x", encoding="utf-8") as f:
            f.write("%s\ndef targets_%d():\n%s" % (imports, i, "".join(calls)))
    source.write()
    path = os.path.join(directory, "BUILD.bazel")
    with open(path, encoding="utf-8") as f:
        text = re.sub(r"\n{3,}", "\n\n", f.read())
    with open(path, "w", encoding="utf-8") as f:
        f.writelines('load(":targets_%d.bzl", "targets_%d")\n' % (i, i) for i in range(len(functions)))
        f.write(text.rstrip("\n") + "\n\n")
        f.writelines("targets_%d()\n" % i for i in range(len(functions)))
