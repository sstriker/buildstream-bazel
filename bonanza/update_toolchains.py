#!/usr/bin/env python3
"""Updates freedesktop_sdk/toolchains.bzl, which has the compilers that elements use.

    update_toolchains.py [--elements=<element>,...] [<command>...]

The command is the one to build with, up to and including "build". The default is
bonanza_bazel build. It gets run in the current directory.

This inspects the sandboxes of elements, which builds all that these have. It starts with
enough elements to have seen each dependency, or with the given ones. Next are those that
build what the compilers consist of, and one for each combination of these parts. So a few
elements suffice to find all compilers that build each other. It prints how many
dependencies it hasn't seen, as these could have others.

Run this after an update of the project that changes what its compilers consist of.
"""

import base64
import concurrent.futures
import gzip
import json
import os
import re
import subprocess
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DIRECTORY = os.path.join(ROOT, "bonanza", "freedesktop_sdk")

HEADER = '''\
"""The compilers that elements use. Written by update_toolchains.py."""

'''

# What stages.bzl needs to know.
FIELDS = (
    "name", "family", "version", "exec_cpu", "target_cpu", "sysroot", "links", "same_as", "depth", "built_by",
    "driver_providers", "program_providers", "implicit_providers", "providers")


def dependencies(element):
    return {name for _, names in element.get("layout", []) for name in names}


def report(command, name):
    """Returns the toolchains in the sandbox of an element."""
    package = name.removesuffix(".bst").replace(":", "/")
    result = subprocess.run(
        command + ["@toolchains_sdk//%s:report" % package], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        text=True, errors="replace", check=False)
    match = re.search(r"TOOLCHAINS<([A-Za-z0-9+/=\s]*)>", result.stdout)
    if not match:
        sys.exit("%s\nCould not inspect the sandbox of %s" % (result.stdout[-4000:], name))
    return json.loads(gzip.decompress(base64.b64decode(re.sub(r"\s", "", match[1]))))


class Project:
    def __init__(self, elements):
        self.elements = elements
        self.builds = {name: dependencies(e) for name, e in elements.items() if e.get("type") == "build"}
        self.inspected = {}

    def origins(self, name):
        """Returns the elements that build what an element has."""
        element = self.elements[name]
        if element.get("type") in ("compose", "filter", "stack"):
            return {origin for d in dependencies(element) for origin in self.origins(d)}
        return {name} if name in self.builds else set()

    def cover(self):
        """Returns few elements of which the sandboxes have all dependencies."""
        left, result = set().union(*self.builds.values()), []
        while left:
            name = max(sorted(self.builds), key=lambda n: len(self.builds[n] & left))
            result.append(name)
            left -= self.builds[name]
        return result

    def toolchains(self):
        return [t for found in self.inspected.values() for t in found]

    def following(self):
        """Returns what to inspect next."""
        result = set()
        parts = {p for t in self.toolchains() for p in main_providers(t)}
        for part in parts:
            result |= self.origins(part)
        # A compiler can have a C library, or C++ headers, in some sandboxes only.
        for drivers in {tuple(t["driver_providers"]) for t in self.toolchains()}:
            users = [name for name in sorted(self.builds) if self.builds[name] >= set(drivers)]
            seen = {frozenset(self.builds[name] & parts) for name in self.inspected}
            for name in users:
                available = frozenset(self.builds[name] & parts)
                if available not in seen:
                    seen.add(available)
                    result.add(name)
        return sorted(result - set(self.inspected))

    def compilers(self, toolchains):
        """Returns the elements that are part of compilers, and whether that is just for their programs."""
        result, sources = {}, set()
        for t in toolchains:
            always = set(t["driver_providers"]) | set(t["implicit_providers"])
            for part in main_providers(t):
                for name in {part} | self.origins(part):
                    result[name] = result.get(name, True) and part not in always
                    if part in t["driver_providers"]:
                        sources.add(self.source(name))
        # Others that build the same compiler, which no element in here uses. This doesn't
        # go for other parts: the headers of Linux have the same source as the kernel.
        for name in self.builds:
            if self.source(name) in sources - {None}:
                result.setdefault(name, False)
        # What takes files from any of these.
        for name, element in self.elements.items():
            if element.get("type") in ("compose", "filter") and len(dependencies(element)) == 1:
                for origin in self.origins(name) & set(result):
                    result.setdefault(name, result[origin])
        return result

    def source(self, name):
        """Returns the file name of the main source of an element, without any version."""
        sources = self.elements[name].get("sources") or [{}]
        urls = sources[0].get("urls") or [""]
        return re.sub(r"[-_.]?\d[\w.-]*$", "", urls[0].rpartition("/")[2]) or None


def main_providers(toolchain):
    return {*toolchain["driver_providers"], *toolchain["program_providers"], *toolchain["implicit_providers"]}


def converge(inspected, elements):
    with tempfile.TemporaryDirectory() as directory:
        arguments = []
        for i, (name, toolchains) in enumerate(sorted(inspected.items())):
            path = "%s/%d.json" % (directory, i)
            with open(path, "w", encoding="utf-8") as f:
                json.dump(toolchains, f)
            arguments.append("%s=%s" % (name, path))
        with open(directory + "/sources.json", "w", encoding="utf-8") as f:
            json.dump({
                name: sorted(dependencies(e)) for name, e in elements.items()
                if e.get("type") in ("compose", "filter", "stack")}, f)
        subprocess.run([
            "go", "run", "./converter/cmd/recognize-toolchain", "converge",
            "--sources", directory + "/sources.json", "--out", directory + "/out.json", *arguments], check=True, cwd=ROOT)
        with open(directory + "/out.json", encoding="utf-8") as f:
            return json.load(f)["toolchains"]


def starlark(value, indent=""):
    """Formats a value like Buildifier does."""
    inner = indent + "    "
    if isinstance(value, dict) and value:
        return "{\n%s%s}" % ("".join(
            "%s%s: %s,\n" % (inner, json.dumps(k), starlark(v, inner)) for k, v in value.items()), indent)
    if isinstance(value, list) and len(value) > 1 or value and isinstance(value, list) and isinstance(value[0], dict):
        return "[\n%s%s]" % ("".join("%s%s,\n" % (inner, starlark(v, inner)) for v in value), indent)
    return {True: "True", False: "False"}[value] if isinstance(value, bool) else json.dumps(value)


def main():
    arguments, chosen = sys.argv[1:], None
    if arguments and arguments[0].startswith("--elements="):
        chosen = arguments.pop(0).partition("=")[2].split(",")
    command = arguments or ["bonanza_bazel", "build"]
    with open(DIRECTORY + "/elements.json", encoding="utf-8") as f:
        elements = json.load(f)["elements"]
    project = Project(elements)
    names = chosen or project.cover()
    while names:
        print("Inspecting " + " ".join(names), flush=True)
        with concurrent.futures.ThreadPoolExecutor(3) as executor:
            project.inspected |= zip(names, executor.map(lambda name: report(command, name), names))
        names = project.following()
    toolchains = converge(project.inspected, elements)
    for t in toolchains:
        if t.get("unknown"):
            sys.exit("It isn't known what %s is from" % " ".join(t["unknown"]))
        if t.get("varies"):
            sys.exit("The files of %s aren't the same for all elements" % t["name"])
    compilers = project.compilers(toolchains)
    with open(DIRECTORY + "/toolchains.bzl", "w", encoding="utf-8") as f:
        f.write(HEADER)
        f.write("TOOLCHAINS = %s\n\n" % starlark([{k: t[k] for k in FIELDS if k in t} for t in toolchains]))
        f.write("# Elements that are part of these, and whether that is just for their programs.\n")
        f.write("COMPILER_ELEMENTS = %s\n" % starlark(dict(sorted(compilers.items()))))
    seen = set().union(*(project.builds[name] for name in project.inspected))
    print("%d toolchains, and %d dependencies of elements that haven't been seen" % (
        len(toolchains), len(set().union(*project.builds.values()) - seen)))


if __name__ == "__main__":
    main()
