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

options = json.loads(sys.argv[1])
package = "elements/" + options["element"]
root = os.path.abspath(package)
source = os.path.join(root, options["source_subdir"])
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
if len(sys.argv) > 2:
    with open(sys.argv[2]) as f:
        elements = json.load(f)["elements"]
    for element in elements:
        label = element.get("umbrella_label")
        if label:
            directory, _, name = label.removeprefix("//").partition(":")
            os.makedirs(directory, exist_ok=True)
            with open(directory + "/BUILD.bazel", "w") as f:
                f.write('load("@rules_cc//cc:defs.bzl", "cc_library")\n\ncc_library(\n'
                        '    name = %s,\n    visibility = ["//visibility:public"],\n    deps = %s,\n)\n'
                        % (json.dumps(name), json.dumps(element["umbrella_deps"])))

if not os.path.exists("BUILD.bazel"):
    open("BUILD.bazel", "w").close()
