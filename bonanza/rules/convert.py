"""Converts the CMake project below elements/: convert.py <options> [<imports manifest>]

Runs inside of the rootfs, with the repository as the current directory.
Equivalent to try_bazel_build() in scripts/run-survey.sh.
"""

import json
import os
import re
import shutil
import subprocess
import sys

import compact

options = json.loads(sys.argv[1])
package = "elements/" + options["element"]
root = os.path.abspath(package)
source = os.path.normpath(os.path.join(root, options["source_subdir"]))
os.makedirs("conversion")

# The project's own Bazel support would conflict with the converter's output.
FOREIGN = {
    "BUILD", "BUILD.bazel", "WORKSPACE", "WORKSPACE.bazel", "MODULE.bazel",
    "MODULE.bazel.lock", "REPO.bazel", ".bazelignore", ".bazelrc", ".bazelversion",
}
for directory, _, files in os.walk(root):
    for name in FOREIGN.intersection(files):
        os.unlink(os.path.join(directory, name))

for pair in options["prune_subdirs"]:
    lists, _, subdir = pair.partition(":")
    path = os.path.join(root, lists)
    with open(path) as f:
        text = f.read()
    text, count = re.subn(
        r"(?m)^(\s*)(add_subdirectory\(%s\))" % re.escape(subdir), r"\1# pruned: \2", text)
    if not count:
        sys.exit("%s has no add_subdirectory(%s)" % (lists, subdir))
    with open(path, "w") as f:
        f.write(text)


def run(log, command):
    with open("conversion/" + log, "wb") as f:
        status = subprocess.run(command, stdout=f, stderr=subprocess.STDOUT).returncode
    return status


def configuration_types():
    """The build types that the project declares, or CMake's own if it has none."""
    build = "/tmp/detect"
    status = run("detect.log", ["cmake", "-S", source, "-B", build, "-G", "Ninja Multi-Config"])
    types = ""
    if status == 0:
        with open(build + "/CMakeCache.txt") as f:
            found = re.search(r"(?m)^CMAKE_CONFIGURATION_TYPES[^=]*=(.*)$", f.read())
        types = found.group(1).replace(";", ",") if found else ""
    shutil.rmtree(build, ignore_errors=True)
    return types


command = ["convert-element-cmake", "--source-root", source]
types = configuration_types()
if types:
    command.append("--build-types=" + types)
if options["split_packages"]:
    command.append("--split-packages")
if options["source_subdir"]:
    command += ["--element-source-root", root]
# Bazel links cc_library() statically, so convert what CMake does for that.
command += ["--cmake-define", "BUILD_SHARED_LIBS=OFF"]
command += options["convert_flags"]
if len(sys.argv) > 2:
    command.append("--imports-manifest=" + sys.argv[2])
if options["install_export"]:
    command.append("--emit-install-export-config")
command += [
    "--detect-fused-sources",
    "--bazel-package-path", package,
    "--conversion-todos-report", "conversion/todos.json",
    "--out-failure", "conversion/failure.json",
    "--out-build", root + "/BUILD.bazel",
    "--out-config-settings", "config/BUILD.bazel",
]
with open("conversion/command.json", "w") as f:
    json.dump(command, f, indent=1)
status = run("convert.log", command)
if status:
    with open("conversion/convert.log", errors="replace") as f:
        sys.stderr.write(f.read()[-8000:])
    sys.exit(status)

# Packages that model find_package() of a project whose include directory
# exposes the headers of all of its targets.
umbrellas = {}
if len(sys.argv) > 2:
    with open(sys.argv[2]) as f:
        elements = json.load(f)["elements"]
    for element in elements:
        label = element.get("umbrella_label")
        if label and label.startswith("//"):
            directory, _, name = label.removeprefix("//").partition(":")
            os.makedirs(directory, exist_ok=True)
            with open(directory + "/BUILD.bazel", "w") as f:
                f.write('load("@rules_cc//cc:defs.bzl", "cc_library")\n\ncc_library(\n'
                        '    name = %s,\n    visibility = ["//visibility:public"],\n    deps = %s,\n)\n'
                        % (json.dumps(name), json.dumps(element["umbrella_deps"])))
            for dep in element["umbrella_deps"]:
                module = umbrellas.setdefault(dep.partition("//")[0], (label, set()))
                module[1].add(dep)



def through_umbrella(lines):
    """Replaces libraries that are private to their project by its umbrella.

    CMake lists all libraries that end up on the command line of the linker,
    including ones that the project does not expose to others.
    """
    listed = set()
    for line in lines:
        if not line.startswith("        "):
            listed.clear()
        dep = re.fullmatch(r' +"((@[^/"]+)//[^"]+)",\n', line)
        label, public = umbrellas.get(dep[2] if dep else None, (None, ()))
        if label and dep[1] not in public:
            line = line.replace(dep[1], label)
        entry = line.strip()
        if entry.startswith('"//') or dep:
            if entry in listed:
                continue
            listed.add(entry)
        yield line


# What the shell of the worker provides, if only to run genrule-setup.sh.
BASIC_COMMANDS = {
    "bash", "cat", "chmod", "cp", "echo", "env", "false", "ln", "mkdir", "mktemp", "mv", "printf",
    "rm", "sed", "sh", "test", "touch", "true",
}


def add_to(lines, begin, end, attribute, labels):
    """Extends an attribute, that a list of strings is the value of."""
    entries = "".join('        "%s",\n' % label for label in labels)
    for i in range(begin, end):
        single = re.fullmatch(r"    %s = \[(.+)\],(  #.*)?\n" % attribute, lines[i])
        if single:
            lines[i] = "    %s = [\n        %s,\n%s    ],%s\n" % (attribute, single[1], entries, single[2] or "")
            return
        if lines[i] == "    %s = [\n" % attribute:
            lines[i] += entries
            return
    lines[end - 1] += "    %s = [\n%s    ],\n" % (attribute, entries)


def use_rootfs(lines):
    """Runs the programs of genrules inside of the rootfs, instead of those of the worker."""
    begin = 0
    for i, line in enumerate(lines):
        if line == "genrule(\n":
            begin = i
        command = re.match(r'    cmd = "([a-z][\w.+-]*) ', line)
        if (not command or command[1] in BASIC_COMMANDS
                or not os.path.exists("/usr/bin/" + command[1])
                or re.search(r"\$(<|\(SRCS\))", line)):
            continue
        lines[i] = line.replace(command[1], "$(execpath @ubuntu_rootfs//:enter.sh) " + command[1], 1)
        end = next(j for j in range(i, len(lines)) if lines[j].startswith(")"))
        add_to(lines, begin, end, "tools", ["@ubuntu_rootfs//:enter.sh"])
        # Not in tools, as Bonanza wants these to be executable.
        add_to(lines, begin, end, "srcs", ["@ubuntu_rootfs//:rootfs"])


def use_cmake(lines):
    """Replaces the path of the CMake that the project got converted with."""
    cmake = re.compile(r'%s(?=[ "\\])' % re.escape(shutil.which("cmake")))
    begin = 0
    for i, line in enumerate(lines):
        if line == "genrule(\n":
            begin = i
        if not line.startswith("    cmd = ") or not cmake.search(line):
            continue
        # Commands that change the directory keep the original one in $root.
        root = "$$root/" if 'root=\\"$$PWD\\"' in line else ""
        lines[i] = cmake.sub(lambda _: root + "$(execpath @converter_tools//:cmake/bin/cmake)", line)
        end = next(j for j in range(i, len(lines)) if lines[j].startswith(")"))
        add_to(lines, begin, end, "tools", ["@converter_tools//:cmake/bin/cmake"])
        add_to(lines, begin, end, "srcs", ["@converter_tools//:cmake_modules"])


WELL_KNOWN_PROTOS = (
    "any", "api", "descriptor", "duration", "empty", "field_mask", "source_context", "struct",
    "timestamp", "type", "wrappers",
)


def use_protobuf(lines):
    """Has protoc import the .proto files of @protobuf, and not those of an installed one."""
    begin = 0
    for i, line in enumerate(lines):
        if line == "genrule(\n":
            begin = i
        if not line.startswith("    cmd = "):
            continue
        for include in re.findall(r'-I (/[^ $\\"]+)(?= )', line):
            if not os.path.exists(include + "/google/protobuf/any.proto"):
                continue
            labels = ["@protobuf//src/google/protobuf:%s.proto" % name for name in WELL_KNOWN_PROTOS]
            lines[i] = lines[i].replace(
                "-I %s " % include, "-I $$(p=$(execpath %s); echo $${p%%/google/protobuf/*}) " % labels[0])
            end = next(j for j in range(i, len(lines)) if lines[j].startswith(")"))
            add_to(lines, begin, end, "srcs", labels)


def prefer_headers(lines):
    """Finds headers in some directories before those of other projects."""
    copts = []
    for directory in options["quote_includes"]:
        copts += ["-iquote", "%s%s/%s" % (options["external_root"], package, directory)]
    for i, line in enumerate(lines):
        if copts and line in ("cc_binary(\n", "cc_library(\n", "cc_test(\n"):
            end = next(j for j in range(i, len(lines)) if lines[j].startswith(")"))
            add_to(lines, i, end, "copts", copts)


def replace_labels(lines):
    """Uses other targets than those of the imports manifest."""
    for old, new in options["replace_labels"].items():
        # Those of all targets in a package if it ends with a colon.
        label = re.compile(re.escape(old) + ("" if old.endswith(":") else r"(?![\w/.:+-])"))
        lines[:] = [label.sub(lambda _: new, line) for line in lines]


# Commands of genrules refer to some sources by their path in the main
# repository. This one is external.
in_command = re.compile(r"(?:(?<![\w/.:@+-])|(?<=-I)|(?<=\$\$root/))(?=%s(?:/|\b))" % re.escape(package))


def response_files(lines):
    """Adjusts the files that commands get arguments from, like the ones of VTK."""
    begin = 0
    for i, line in enumerate(lines):
        if line == "write_file(\n":
            begin = i
        elif re.match(r'    out = ".*\.(args|data)",$', line) and begin:
            end = next(j for j in range(i, len(lines)) if lines[j].startswith(")"))
            for j in range(begin, end):
                if lines[j].startswith("        "):
                    lines[j] = in_command.sub(lambda _: options["external_root"], lines[j])


for directory, _, files in os.walk(root):
    if "BUILD.bazel" in files:
        path = os.path.join(directory, "BUILD.bazel")
        with open(path, encoding="utf-8") as f:
            lines = f.readlines()
        for i, line in enumerate(lines):
            if line.startswith("    cmd = "):
                line = in_command.sub(lambda _: options["external_root"], line)
                # Bonanza lacks the former, and this is not the main repository.
                lines[i] = line.replace("$(GENDIR)", "$(BINDIR)/" + options["external_root"].rstrip("/"))
        response_files(lines)
        use_cmake(lines)
        use_protobuf(lines)
        use_rootfs(lines)
        replace_labels(lines)
        prefer_headers(lines)
        if umbrellas:
            lines = through_umbrella(lines)
        with open(path, "w", encoding="utf-8") as f:
            f.writelines(lines)
        compact.compact(directory)

if not os.path.exists("BUILD.bazel"):
    open("BUILD.bazel", "w").close()
