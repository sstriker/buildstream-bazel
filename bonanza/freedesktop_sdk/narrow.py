"""Stages the sources of an element, without what conversions don't depend on.

    narrow.py <options.json> <sources> <project> <rootfs> <output>

The output has the directory tree, and links.json with links to outside of it.

Converters ask the build system what it would run. That doesn't depend on the
code in source files, so an edit of one needn't repeat a conversion: see "Edit
scenarios" in docs/architecture.md. Of these files only the lines that include
others remain, as converters use these to declare headers. For the same reason
the Git repository goes, unless the project seems to use that.

Projects compile some sources to find out what the system supports. These need
to remain as they are, or the outcome would differ. They are recognized by what
the build system's own files say about them.
"""

import hashlib
import json
import os
import re
import shutil
import struct
import sys

import build_element

CODE = re.compile(r".*\.(c|cc|cpp|cxx|c\+\+|C|m|mm|s|S|asm)")
INCLUDE = re.compile(rb"^[ \t]*[#%][ \t]*(?:include|include_next|import)\b.*$|^[ \t]*#[ \t]*define[ \t]+\w+[ \t]*(?:\"[^\"\n]+\"|<[^>\n]+>).*$", re.M)
BUILD_FILES = re.compile(r"meson\.build|CMakeLists\.txt|.*\.cmake|setup\.py|.*\.py")
# Calls that compile, run or read a file while configuring.
CHECK = re.compile(
    r"\b(?:compiles|links|run|preprocess|try_compile|try_run|check_\w+|file|configure_file|run_command|read|hash|execute_process|open)"
    r"\s*\(", re.I)
# Including names that consist of variables, such as check_${name}.c.
NAME = re.compile(r"(?:[\w.+-]|\$\{\w+\}|@\w+@)+\.(?:c|cc|cpp|cxx|C|m|mm|s|S|asm)\b")
VARIABLE = re.compile(r"\$\{\w+\}|@\w+@")
# Reads a file of which only a variable has the name. It can be any of those that
# the build file mentions.
READ_VARIABLE = re.compile(r"(?:configure_file\s*\(|file\s*\(\s*(?:READ|STRINGS|COPY)\b)\s*\"?[^\s\")]*\$\{\w+\}\"?\s", re.I)

# Files that may run Git, and what tells that they do. URLs don't.
MAY_USE_GIT = re.compile(r"meson_options\.txt|.*\.(sh|pl|in)|" + BUILD_FILES.pattern)
GIT = re.compile(rb"(?<![a-z0-9@.])git(?![a-z0-9@.:/])|vcs_tag|(?<![\w-])\.git\b", re.I)


def arguments(text, start):
    """The arguments of a call, given the position after its parenthesis."""
    depth = 1
    for match in re.compile(r"[()]").finditer(text, start):
        depth += 1 if match[0] == "(" else -1
        if not depth:
            return text[start:match.start()]
    return text[start:]


def used_while_configuring(root):
    """Patterns of the names of sources whose content the build system uses by itself."""
    result = set()
    for directory, _, names in os.walk(root):
        for name in filter(BUILD_FILES.fullmatch, names):
            path = os.path.join(directory, name)
            if not os.path.isfile(path):
                continue
            with open(path, encoding="utf-8", errors="replace") as f:
                text = f.read()
            used = [text] if READ_VARIABLE.search(text) else [arguments(text, c.end()) for c in CHECK.finditer(text)]
            for source in {n for u in used for n in NAME.findall(u)}:
                result.add(".*".join(map(re.escape, VARIABLE.split(source))))
    return result


def uses_git(root):
    """Whether what a project builds could depend on its Git repository."""
    # Python's build backends may do so without being told to.
    if any(os.path.exists("%s/%s" % (root, name)) for name in ("pyproject.toml", "setup.py")):
        return True
    for directory, directories, names in os.walk(root):
        directories[:] = [d for d in directories if d != ".git"]
        for name in names:
            path = os.path.join(directory, name)
            if os.path.isfile(path) and (MAY_USE_GIT.fullmatch(name) or os.access(path, os.X_OK)):
                with open(path, "rb") as f:
                    if GIT.search(f.read()):
                        return True
    return False


def ignore_changes(index):
    """Has Git assume that files are unchanged, as projects can put that in their version.

    This also removes what differs each time that Git creates the files."""
    with open(index, "rb") as f:
        data = bytearray(f.read())
    signature, version, entries = struct.unpack_from(">4sII", data)
    if signature != b"DIRC" or version not in (2, 3):
        return
    offset = 12
    for _ in range(entries):
        # Times, device and inode; owner and size. The mode is in between.
        data[offset:offset + 24] = bytes(24)
        data[offset + 28:offset + 40] = bytes(12)
        flags = offset + 60
        data[flags] |= 0x80
        extended = 2 if data[flags] & 0x40 else 0
        end = data.index(0, flags + 2 + extended)
        # Entries end with one up to eight zeros, for alignment.
        offset += (end - offset) // 8 * 8 + 8
    # A checksum of zeros isn't verified, but not all versions support that.
    data[-20:] = hashlib.sha1(data[:-20]).digest()
    os.unlink(index)
    with open(index, "wb") as f:
        f.write(data)


def narrow(root):
    keep = re.compile("|".join(sorted(used_while_configuring(root))) or "(?!)")
    if not uses_git(root):
        for directory, directories, _ in os.walk(root):
            if ".git" in directories:
                directories.remove(".git")
                shutil.rmtree(directory + "/.git")
    for directory, directories, names in os.walk(root):
        if os.path.isfile(directory + "/.git/index"):
            ignore_changes(directory + "/.git/index")
        # As in internal/shadow/allowlist.go.
        directories[:] = [d for d in directories if d not in (".git", "cmake", "CMake", "cmake_modules")]
        for name in names:
            path = os.path.join(directory, name)
            if CODE.fullmatch(name) and not keep.fullmatch(name) and os.path.isfile(path) and not os.path.islink(path):
                with open(path, "rb") as f:
                    lines = INCLUDE.findall(f.read())
                with open(path, "wb") as f:
                    f.write(b"".join(line + b"\n" for line in lines))
                os.utime(path, (build_element.SOURCE_TIME, build_element.SOURCE_TIME))


def remove_outside_links(root):
    """Removes links to what isn't in the project, and returns these.

    Bonanza would look for that on the worker."""
    result = {}
    for directory, directories, names in os.walk(root):
        for name in directories + names:
            path = os.path.join(directory, name)
            if os.path.islink(path):
                target = os.readlink(path)
                resolved = os.path.normpath(os.path.join(directory, target))
                if os.path.isabs(target) or not (resolved + "/").startswith(root + "/"):
                    result[os.path.relpath(path, root)] = target
                    os.unlink(path)
    return result


def main():
    options, sources, project, rootfs, output = sys.argv[1:]
    with open(options, encoding="utf-8") as f:
        element = json.load(f)["element"]
    os.umask(0o022)
    os.makedirs(output)
    build = build_element.Build(element, *map(os.path.abspath, (sources, project, rootfs, output)), {})
    build.stage_sources(element["build-root"])
    root = build.stage.root + "/" + build.stage.directory(element["build-root"])
    narrow(root)
    build_element.write(output + "/links.json", json.dumps(remove_outside_links(root), indent=1, sort_keys=True))
    os.rename(root, output + "/tree")


if __name__ == "__main__":
    main()
