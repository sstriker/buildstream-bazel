"""Has configure.py not depend on headers of other elements that it doesn't open.

    headers.py omit <name> <interface> <output>
    headers.py select <output> <sources> <previous> <needed> [<name>=<interface>...]

The first command copies what configure.py uses of an interface, see introspect.py. Its
headers and documentation consist of a marker, like sources do: see narrow.py. The marker
is followed by //<name>//<path>, in which the path is relative to the root.

The second one writes the actual headers that configure.py replaces these with. It starts
with the ones that the project's configure script mentions, and those that these include in
turn. If that needs others nevertheless, the next attempt has them in addition: <previous>
is what this wrote before, and <needed> lists what was missing. Either can be empty.

This uses all headers, so it runs for any edit of one. As opposed to that, configure.py
only runs again if one of the selected headers changes. The output has the files, and
index.json with the name of each after the marker.
"""

import hashlib
import json
import os
import re
import shutil
import sys

import build_element
import introspect
import narrow

OMITTED = re.compile(
    r"usr/(?:lib/.*/)?include/.+|usr/lib/.*\.h|usr/share/(?:doc|gtk-doc|help|info|locale|man)/.+")
# What tells which headers get looked for.
CHECKS = re.compile(r"configure|configure\.(?:ac|in)|.*\.m4|Makefile\.PL")
MENTIONED = re.compile(rb"[\w+./-]+\.h(?:h|pp|xx)?\b")
FILES = ("placeholders.json", "public.json", "tree.json", "uses.json")


def marker_name(name, path):
    return "//%s//%s" % (name, path)


def omit(name, interface, output):
    os.makedirs(output)
    for file in FILES:
        shutil.copyfile("%s/%s" % (interface, file), "%s/%s" % (output, file))
    for path in build_element.Artifact(interface).files():
        source, target = "%s/files/%s" % (interface, path), "%s/files/%s" % (output, path)
        os.makedirs(os.path.dirname(target), exist_ok=True)
        # Those that are empty are placeholders already.
        if OMITTED.fullmatch(path) and os.path.getsize(source) and "\n" not in path:
            build_element.write(target, "%s%s\n" % (narrow.MARKER, marker_name(name, path)))
        else:
            shutil.copy(source, target)


class Headers:
    """The headers of interfaces, by path."""

    def __init__(self, interfaces):
        self.files = {}
        self.names = {}
        # The directories that compilers look in by themselves, or that pkg-config lists.
        self.roots = {"usr/include", "usr/include/x86_64-linux-gnu"}
        for name, interface in interfaces:
            for path in build_element.Artifact(interface).files():
                full = "%s/files/%s" % (interface, path)
                if OMITTED.fullmatch(path):
                    self.files[path] = full
                    self.names[marker_name(name, path)] = path, full
                elif re.search(r"/pkgconfig/[^/]+\.pc$", path):
                    with open(full, encoding="utf-8", errors="replace") as f:
                        self.roots.update(d.strip("/") for d in introspect.include_directories(f.read()))

    def find(self, include, directory=None):
        """Returns the paths of those that an #include directive can refer to."""
        paths = {os.path.normpath("%s/%s" % (root, include)) for root in {*self.roots, directory} - {None}}
        return paths & self.files.keys()

    def mentioned(self, sources):
        """Returns the paths of those that the scripts of a project may check for."""
        result = set()
        for directory, _, names in os.walk(sources):
            for path in (os.path.join(directory, name) for name in names if CHECKS.fullmatch(name)):
                if os.path.isfile(path):
                    with open(path, "rb") as f:
                        for include in set(MENTIONED.findall(f.read())):
                            result |= self.find(include.decode())
        return result

    def included(self, paths):
        """Returns these, and what they include."""
        result, queue = set(), set(paths)
        while queue:
            path = queue.pop()
            if path not in result:
                result.add(path)
                for include in introspect.includes(self.files[path]):
                    queue |= self.find(include, os.path.dirname(path))
        return result


def select(output, sources, previous, needed, *interfaces):
    headers = Headers([argument.split("=", 1) for argument in interfaces])
    names = set()
    for path in (previous and previous + "/index.json", needed):
        if path:
            with open(path, encoding="utf-8") as f:
                names.update(json.load(f))
    # An edit can have removed some.
    paths = headers.included({headers.names[name][0] for name in names if name in headers.names} | headers.mentioned(sources))
    os.makedirs(output)
    index = {}
    for name, (path, full) in sorted(headers.names.items()):
        # Others can provide the same path, in which case either could be the one that is used.
        if (path in paths or name in names) and os.path.getsize(full):
            index[name] = hashlib.sha256(name.encode()).hexdigest()[:32]
            shutil.copyfile(full, "%s/%s" % (output, index[name]))
    build_element.write(output + "/index.json", json.dumps(index, indent=0, sort_keys=True))


if __name__ == "__main__":
    {"omit": omit, "select": select}[sys.argv[1]](*sys.argv[2:])
