"""Records how the commands of an element build it, to derive BUILD files from.

A recording is a directory that contains:

    <n>.trace       what the command with that index ran, written by build-tracer
    files/          files that the build created or changed, such as headers,
                    including sources that it deleted after compiling them
    changes.json    paths of other changes, relative to the root of the sources:
                    compiled code, for which knowing that it exists suffices,
                    symlinks and their targets, and what got deleted
    reads.json      headers and libraries of dependencies that got used, and
                    which element each of them is from

The sources themselves are not part of it.
"""

import hashlib
import json
import os
import re
import shutil

# Large files that a build generates are typically data, which conversions don't
# need. Code can be large as well: LLVM generates a header that exceeds this.
MAXIMUM_SIZE = 16 << 20
CODE = re.compile(r".*\.([chS]|cc|cpp|cxx|hh|hpp|hxx|inc|inl|ipp|tcc|def|tbl|s)")


# These differ every time: logs with times or names of temporary files, and what
# checks of CMake and Autoconf leave behind in directories with random names.
VOLATILE = re.compile(r"(.*/)?(config\.log|\.ninja_deps|\.ninja_log|CMakeConfigureLog\.yaml|CMakeScratch/.*)")
TEMPORARY = re.compile(r"(.*/)?conf[A-Za-z0-9]{6}/(conf[a-z]*\.h|defines\.awk|out|stdin|subs1?\.awk)")


def snapshot(root):
    """Maps the paths of all files to what identifies their contents.

    Bonanza's workers don't store modification times.
    """
    result = {}
    for directory, directories, names in os.walk(root):
        if ".git" in directories:
            directories.remove(".git")
        for name in names + directories:
            path = os.path.join(directory, name)
            relative = path[len(root) + 1:]
            if os.path.islink(path):
                result[relative] = "link", os.readlink(path)
            elif os.path.isfile(path):
                with open(path, "rb") as f:
                    result[relative] = "file", hashlib.file_digest(f, "blake2b").digest()
    return result


def is_excluded(path):
    """Returns whether knowing that a file exists suffices."""
    return is_compiled(path) or os.path.getsize(path) > MAXIMUM_SIZE and not CODE.fullmatch(path)


def is_compiled(path):
    with open(path, "rb") as f:
        return f.read(8).startswith((b"\x7fELF", b"!<arch>\n", b"!<thin>\n"))


# Libraries whose name has a version get read by programs that use them, as
# opposed to the linker. Plugins don't have the prefix of libraries.
RELEVANT = re.compile(r".*/include/.*|.*\.(a|h|o)|.*/lib[^/]*\.so")


def origins(build, reads):
    """Determines which dependencies provide files."""
    result = {}
    for read in filter(RELEVANT.fullmatch, sorted(reads)):
        path = os.path.normpath(read)
        # Like Tree.directory(), as symlinks may be relative to the root.
        for _ in range(40):
            parent, _, name = path.rpartition("/")
            resolved = "%s/%s" % (build.stage.directory(parent), name)
            full = "%s/%s" % (build.stage.root, resolved)
            if not os.path.islink(full):
                break
            path = os.path.normpath(os.path.join("/" + parent.strip("/"), os.readlink(full)))
        if not os.path.isfile(full):
            continue
        for location, names in reversed(build.spec["layout"]):
            prefix = location.strip("/") + "/" if location != "/" else ""
            if not resolved.startswith(prefix):
                continue
            relative = resolved[len(prefix):].lstrip("/")
            for name in reversed(names):
                candidate = "%s/files/%s" % (build.artifacts[name].path, relative)
                if os.path.exists(candidate) and os.path.samefile(candidate, full):
                    result.setdefault(name, {})[read] = relative
                    break
            else:
                continue
            break
        else:
            # Written by integration commands, or by this element.
            result.setdefault("", {})[read] = resolved
    return result


def run_commands(build, tracer, output):
    """Runs all commands of an element that builds something from sources."""
    spec = build.spec
    root = "%s/%s" % (build.stage.root, build.stage.directory(spec["build-root"]))
    # In the sandbox, this is /tmp.
    shutil.copy(tracer, build.tmp + "/build-tracer")
    before = snapshot(root)
    reads = set()
    for i, command in enumerate(spec["commands"]):
        trace = "%d.trace" % i
        build.run(command, spec["environment"], spec["directory"], [
            "/tmp/build-tracer", "--out", "/tmp/" + trace, "--out-reads", "/tmp/reads.json",
            "--out-generated", "/tmp/generated", "--source-root", spec["build-root"], "--"])
        shutil.move("%s/%s" % (build.tmp, trace), "%s/%s" % (output, trace))
        with open(build.tmp + "/reads.json", encoding="utf-8") as f:
            reads.update(json.load(f))
    build.stage.resolved = {"": ""}
    with open(output + "/reads.json", "w", encoding="utf-8") as f:
        json.dump(origins(build, reads), f, indent=0, sort_keys=True)
    after = snapshot(root)
    generated = build.tmp + "/generated"
    for path in snapshot(generated):
        if path not in after and not VOLATILE.fullmatch(path) and not TEMPORARY.fullmatch(path):
            copy = "%s/files/%s" % (output, path)
            os.makedirs(os.path.dirname(copy), exist_ok=True)
            shutil.copyfile("%s/%s" % (generated, path), copy)
    compiled, links = [], {}
    for path, (kind, content) in sorted(after.items()):
        if before.get(path) == (kind, content) or VOLATILE.fullmatch(path):
            continue
        full = "%s/%s" % (root, path)
        if kind == "link":
            links[path] = content
        elif is_excluded(full):
            compiled.append(path)
        else:
            copy = "%s/files/%s" % (output, path)
            os.makedirs(os.path.dirname(copy), exist_ok=True)
            shutil.copyfile(full, copy)
    with open(output + "/changes.json", "w", encoding="utf-8") as f:
        json.dump({
            "compiled": compiled,
            "deleted": sorted(before.keys() - after.keys()),
            "links": links,
        }, f, indent=0, sort_keys=True)
