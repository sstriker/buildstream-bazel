"""Makes the Rust compiler of freedesktop-sdk usable without a sandbox.

    rust_toolchain.py <layout.json> [<name>=<artifact>...]

The layout is that of an element which uses Rust, reduced to the elements that
the compiler consists of. This creates the directories that rust_toolchain() of
rules_rust expects:

    bin/   scripts that run the compiler
    lib/   the compiler, all libraries that it loads, and those of rustlib/

The scripts use the dynamic linker and libraries of lib/, as the ones of the
system that they run on may be older.
"""

import json
import os
import re
import subprocess
import sys

import build_element

TRIPLE = "x86_64-unknown-linux-gnu"
LOADER = "ld-linux-x86-64.so.2"
SELECTED = re.compile(
    r"usr/bin/(rustc|rustdoc)|usr/lib/rustlib/%s/.*|(usr/)?lib(64)?/(x86_64-linux-gnu/)?[^/]*\.so(\.[^/]*)?" % TRIPLE)

RUN = """\
#!/bin/sh
here=${{0%/*}}
case $here in /*) ;; *) here=$PWD/$here ;; esac
lib=$here/{lib}
exec "$lib/{loader}" --library-path "$lib" --argv0 "$here/{name}" "$lib/programs/{name}" "$@"
"""


def script(path, lib):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(RUN.format(lib=lib, loader=LOADER, name=os.path.basename(path)))
    os.chmod(path, 0o755)


def link(source, target):
    os.makedirs(os.path.dirname(target), exist_ok=True)
    if not os.path.exists(target):
        os.link(os.path.realpath(source), target)


def create(layout, artifacts):
    tree = build_element.Tree(os.path.abspath("stage"))
    for location, names in layout:
        for name in names:
            artifacts[name].stage(tree, location, SELECTED.fullmatch)
    directories = [
        d for d in ("stage/usr/lib/x86_64-linux-gnu", "stage/usr/lib", "stage/lib64", "stage/lib") if os.path.isdir(d)]
    loader = next(p for p in (d + "/" + LOADER for d in directories) if os.path.exists(p))
    rustlib = "stage/usr/lib/rustlib/%s" % TRIPLE
    programs = {
        "rustc": "stage/usr/bin/rustc",
        "rustdoc": "stage/usr/bin/rustdoc",
        "rust-objcopy": rustlib + "/bin/rust-objcopy",
    }
    for name, program in programs.items():
        link(program, "lib/programs/" + name)
        libraries = subprocess.run(
            [loader, "--library-path", ":".join(directories), "--list", program],
            stdout=subprocess.PIPE, encoding="utf-8")
        if libraries.returncode or "not found" in libraries.stdout:
            sys.exit("Libraries of %s are missing:\n%s" % (name, libraries.stdout))
        for library, path in re.findall(r"^\s*(\S+) => (\S+)", libraries.stdout, re.M):
            link(path, "lib/" + os.path.basename(library))
    link(loader, "lib/" + LOADER)
    for name in sorted(os.listdir(rustlib + "/lib")):
        # Libraries have their metadata in the .rlib files as well, unless
        # these only refer to an .rmeta file.
        link("%s/lib/%s" % (rustlib, name), "lib/rustlib/%s/lib/%s" % (TRIPLE, name))
    script("bin/rustc", "../lib")
    script("bin/rustdoc", "../lib")
    script("lib/rustlib/%s/bin/rust-objcopy" % TRIPLE, "../../..")
    test()


def test():
    """Fails if the compiler does not work."""
    result = subprocess.run(
        ["bin/rustc", "-", "--crate-type=lib", "--crate-name=test", "--emit=metadata,obj", "--out-dir=test"],
        input=b"pub fn f() -> String { format!(\"{}\", 1) }")
    if result.returncode:
        sys.exit("The compiler does not work")
    version = subprocess.run(["bin/rustc", "--version"], stdout=subprocess.PIPE, check=True, encoding="utf-8").stdout
    with open("version", "w", encoding="utf-8") as f:
        f.write(version.split()[1])


def main():
    layout, *artifacts = sys.argv[1:]
    with open(layout, encoding="utf-8") as f:
        layout = json.load(f)
    os.umask(0o022)
    create(layout, {
        name: build_element.Artifact(path) for name, _, path in (a.partition("=") for a in artifacts)
    })


if __name__ == "__main__":
    main()
