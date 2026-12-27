"""Makes the compiler of an element's sandbox usable without that sandbox.

    toolchain.py <layout.json> <output> [<name>=<artifact>...]

The layout is that of the element, reduced to the elements that belong to the
compiler. The output contains:

    root/      the files of these elements
    bin/       scripts that run the compiler and other tools, with root/ as the
               directory that has the headers and libraries to use
    gcc/       scripts that let the compiler find the programs that it runs

These scripts have the tools use the dynamic linker and libraries of root/, as
the ones of the system that they run on may be older.
"""

import json
import os
import re
import subprocess
import sys

import build_element

TOOLS = ("ar", "as", "c++", "cpp", "g++", "gcc", "gcov", "ld", "nm", "objcopy", "objdump", "ranlib", "strip")
COMPILERS = ("c++", "cpp", "g++", "gcc")

# Programs that GCC runs.
INTERNAL = ("cc1", "cc1plus", "collect2", "lto-wrapper", "lto1", "as", "ld", "ld.bfd", "nm", "strip")

UNUSED = re.compile(
    r"(usr/)?share/.*|(.*/)?lib/debug/.*|(cross|usr)/share/.*|.*\.(la|py|pyc|debug)|(.*/)?lib[^/]*/([^/]*-linux-gnu/)?(git-core|locale|gconv|perl5|python[\d.]*)/.*"
    r"|.*/(cc1obj|cc1objplus|f951|gnat1|gm2.*|cc1gm2|cobol1|d21|go1|jit.*|libgccjit\..*)")

NAMED_BY_SCRIPTS = re.compile(r"ld-linux.*|lib(c|m|mvec|pthread|c_nonshared|pthread_nonshared)\.(a|so(\..*)?)")

RUN = """\
#!/bin/sh
here=${{0%/*}}
case $here in /*) ;; *) here=$PWD/$here ;; esac
top=${{here%/*}}
root=$top/root
lib={library_path}
{prepare}exec "$root/{loader}" --library-path "$lib" --argv0 "$root/{program}" "$root/{program}"{flags} "$@"
"""


# Programs that the compilers have to be able to create.
TESTS = (
    ("gcc", "c", "#include <stdio.h>\nint main(void) { return puts(\"\") < 0; }\n"),
    ("g++", "c++", "#include <iostream>\nint main() { std::cout << 1; }\n"),
)


class Toolchain:
    def __init__(self, layout, output, artifacts):
        self.layout = layout
        self.output = os.path.abspath(output)
        self.root = self.output + "/root"
        self.artifacts = artifacts

    def stage(self):
        """Puts all files in place. There are no symlinks, which Bonanza would alter."""
        tree = build_element.Tree(self.root)
        for location, names in self.layout:
            for name in names:
                self.artifacts[name].stage(tree, location, lambda path: not UNUSED.fullmatch(path + "/") and not UNUSED.fullmatch(path))
        links = [
            os.path.join(directory, name)
            for directory, directories, names in os.walk(self.root)
            for name in names + directories
            if os.path.islink(os.path.join(directory, name))
        ]
        resolved = {link: self.resolve(link[len(self.root):]) for link in links}
        for link, target in resolved.items():
            os.unlink(link)
        # Directories last, as these may refer to files that are links.
        for link, target in sorted(resolved.items(), key=lambda i: os.path.isdir(i[1] or "")):
            if not target or not os.path.isdir(os.path.dirname(link)):
                continue
            if os.path.isfile(target):
                os.link(target, link)
                continue
            # Such as lib64. Only linker scripts refer to files by these names.
            for directory, _, names in os.walk(target):
                for name in filter(NAMED_BY_SCRIPTS.fullmatch, names):
                    copy = os.path.join(link, directory[len(target) + 1:], name)
                    os.makedirs(os.path.dirname(copy), exist_ok=True)
                    os.link(os.path.join(directory, name), copy)

    def resolve(self, path):
        """Follows symlinks relative to the root."""
        done = ""
        parts = [p for p in path.split("/") if p]
        for _ in range(1000):
            if not parts:
                return self.root + done
            part = parts.pop(0)
            if part == "..":
                done = os.path.dirname(done).rstrip("/")
                continue
            full = "%s%s/%s" % (self.root, done, part)
            if os.path.islink(full):
                target = os.readlink(full)
                if target.startswith("/"):
                    done = ""
                parts = [p for p in target.split("/") if p and p != "."] + parts
            elif os.path.exists(full):
                done += "/" + part
            else:
                return None
        return None

    def find(self, *patterns):
        for pattern in patterns:
            for directory, directories, names in sorted(os.walk(self.root)):
                for name in sorted(names):
                    path = os.path.join(directory, name)[len(self.root) + 1:]
                    if re.fullmatch(pattern, path):
                        return path
        return None

    def script(self, name, program, flags="", prepare=""):
        path = "%s/%s" % (self.output, name)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as f:
            f.write(RUN.format(
                flags=flags, library_path=self.library_path, loader=self.loader, prepare=prepare, program=program))
        os.chmod(path, 0o755)

    def create(self):
        self.stage()
        # Cross compilers are in /cross. They come with libraries for another
        # location, whereas the tools themselves use those of the seed.
        prefix = next(p for p in ("cross/", "usr/") if self.find(p + r"bin/([\w.-]+-)?gcc"))
        self.loader = self.find(r"usr/lib/x86_64-linux-gnu/ld-linux-x86-64\.so\.2", r"(usr/)?lib(64)?/ld-linux-x86-64\.so\.2")
        # Those of the C library, and any that the tools come with.
        directories = [os.path.dirname(self.loader), os.path.dirname(self.find(r"(usr/)?lib.*/libz\.so\.1"))]
        for directory, _, names in sorted(os.walk(self.root + "/cross")):
            if any(re.fullmatch(r"lib.*\.so(\.\d+)?", name) for name in names):
                directories.append(directory[len(self.root) + 1:])
        self.library_path = ":".join("$root/" + d for d in dict.fromkeys(directories))
        location = next((l for l, _ in self.layout if l != "/"), "/")
        sysroot = ("$root" + location).rstrip("/")
        gcc = self.find(prefix + r"lib/gcc/[^/]+/[^/]+/crtbegin\.o", prefix + r"lib/gcc/[^/]+/[^/]+/libgcc\.a")
        libexec = os.path.dirname(self.find(prefix + r"libexec/gcc/.*/cc1"))
        # Workers run every action in another directory, which debug information
        # should not refer to.
        flags = (' -B"$top/gcc/" --sysroot="%s" -no-canonical-prefixes -fno-canonical-system-headers'
                 ' -ffile-prefix-map="$(pwd -P)=."'
                 # Bazel orders static libraries by dependency, which converted
                 # targets don't know. cc_config.bzl has the end of the group.
                 # What elements link dynamically is static after conversion.
                 # Like with shared libraries, the first definition is used
                 # if there are more, as is the case for tests of OpenSSL.
                 ' -Wl,-z,muldefs -Wl,--start-group' % sysroot)
        prepare = 'export GCC_EXEC_PREFIX="$root/%slib/gcc/"\n' % prefix
        for name in TOOLS:
            program = self.find(*(p + r"bin/([\w.]+-[\w.-]+-)?%s" % re.escape(name) for p in (prefix, "usr/")))
            if program:
                compiler = name in COMPILERS
                self.script("bin/" + name, program, flags if compiler else "", prepare if compiler else "")
        for name in INTERNAL:
            program = "%s/%s" % (libexec, name)
            if os.path.exists("%s/%s" % (self.root, program)):
                self.script("gcc/" + name, program)
            elif os.path.exists("%s/bin/%s" % (self.output, name)) or name == "ld.bfd":
                program = self.find(*(p + r"bin/([\w.]+-[\w.-]+-)?%s" % re.escape(name) for p in (prefix, "usr/")))
                if program:
                    self.script("gcc/" + name, program)
        self.test(gcc)

    def test(self, gcc):
        """Fails if the compiler can't create programs."""
        directory = os.path.dirname(self.output)
        names = [n for _, names in self.layout for n in names]
        if any("gcc-stage1" in n for n in names) and not any(n.endswith("/glibc.bst") for n in names):
            # Builds the C library, and is not used for anything else.
            tests = (("gcc", "c", "int main(void) { return 0; }\n"),)
            options = ["-c"]
        else:
            tests = TESTS
            options = []
        for name, language, source in tests:
            # The compiler that builds the C library does not have one for C++.
            if name == "g++" and any("gcc-stage1" in n for n in names):
                continue
            result = subprocess.run(
                [os.path.relpath("%s/bin/%s" % (self.output, name)), "-x", language, "-", "-o", "test.out", "-O2", *options],
                input=source.encode(), stdout=sys.stderr)
            if result.returncode:
                sys.exit("%s of %s does not work" % (name, directory))
            os.unlink("test.out")


def main():
    layout, output, *artifacts = sys.argv[1:]
    with open(layout, encoding="utf-8") as f:
        layout = json.load(f)
    os.umask(0o022)
    Toolchain(layout, output, {
        name: build_element.Artifact(path) for name, _, path in (a.partition("=") for a in artifacts)
    }).create()


if __name__ == "__main__":
    main()
