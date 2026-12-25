"""Converts a BuildStream element: convert_element.py <options.json> <build_element.py>

Runs inside of the rootfs, with the repository as the current directory. The
directories build and conversion/prefix are also available as the ones in which
the element expects its sources, and installs files.

Elements that use CMake or Meson have a description of their targets, which gets
converted. Any others are built by their own commands. What the compilers get to
do is then converted instead.
"""

import json
import os
import re
import shlex
import shutil
import subprocess
import sys

import adjust
import compact

LIBRARY_DIRECTORY = "usr/lib/x86_64-linux-gnu"

# Programs that elements expect their dependencies to provide.
TOOLS = "/tmp/tools"
TRIPLET = "x86_64-unknown-linux-gnu"

# All that dependencies install, as if it were a single root directory.
SYSROOT = "/tmp/sysroot"

# Written by builds, and of no use to the converted project.
LEFTOVERS = re.compile(r".*\.(l?o|l?a|d|P?lo|Po|Plo|status)|config\.log|config\.cache")


def run(command, log, **kwargs):
    with open("conversion/" + log, "ab") as f:
        f.write(("+ %s\n" % shlex.join(command)).encode())
        f.flush()
        status = subprocess.run(command, stdin=subprocess.DEVNULL, stdout=f, stderr=subprocess.STDOUT, **kwargs).returncode
    if status:
        with open("conversion/" + log, errors="replace") as f:
            sys.stderr.write(f.read()[-8000:])
        sys.exit("Command failed with exit code %d" % status)


def all_files(root):
    for directory, directories, files in os.walk(root):
        for name in files + [d for d in directories if os.path.islink(os.path.join(directory, d))]:
            yield os.path.join(directory, name)


def stage_sources(element, options, build_element, destination):
    sys.path.insert(0, os.path.dirname(build_element))
    import build_element as driver

    class Staging(driver.Build):
        # This is inside of the rootfs already.
        def tool(self, directory, *command):
            run(list(command), "stage.log", cwd=directory)

    build = Staging(element, options["sources"], options["project"], "", "", {})
    os.rmdir("stage")
    build.stage = driver.Tree(os.path.abspath(destination))
    build.stage_sources("")


def merge_dependencies(dependencies):
    """Makes what dependencies install available, and returns their libraries."""
    imports = []
    os.makedirs(SYSROOT + "/usr")
    for dependency in dependencies:
        shutil.copytree(dependency + "/conversion/prefix", SYSROOT, symlinks=True, dirs_exist_ok=True)
        with open(dependency + "/conversion/exports.json", encoding="utf-8") as f:
            imports += json.load(f)["elements"]
    with open("conversion/imports.json", "w", encoding="utf-8") as f:
        json.dump({"version": 1, "elements": imports}, f, indent=1)


def provide_tools():
    os.mkdir(TOOLS)
    for name in ("ar", "g++", "gcc", "ld", "nm", "objcopy", "objdump", "ranlib", "readelf", "strip"):
        os.symlink("/usr/bin/" + name, "%s/%s-%s" % (TOOLS, TRIPLET, name))
    # Splits off debug information, which is up to Bazel.
    os.symlink("/usr/bin/true", TOOLS + "/freedesktop-sdk-stripper")


def environment(element):
    """That of the element, except for options that are up to Bazel's toolchain."""
    result = {
        name: value for name, value in element["public"]["environment"].items()
        if not name.endswith("FLAGS")
    }
    jobs = str(os.cpu_count())
    libraries = "%s/%s" % (SYSROOT, LIBRARY_DIRECTORY)
    return result | {
        "CPATH": SYSROOT + "/usr/include",
        "JOBS": jobs,
        "LC_ALL": "C.UTF-8",
        "LD_LIBRARY_PATH": libraries,
        "LIBRARY_PATH": libraries,
        "LTOJOBS": "1",
        "MAKEFLAGS": "-j" + jobs,
        "PATH": "%s:%s" % (TOOLS, os.environ["PATH"]),
        # Instead of the directories of the rootfs, which has other versions.
        "PKG_CONFIG_LIBDIR": ":".join(
            "%s/%s/pkgconfig" % (SYSROOT, d) for d in (LIBRARY_DIRECTORY, "usr/lib", "usr/share")),
        "PKG_CONFIG_SYSROOT_DIR": SYSROOT,
    }


def configure_arguments(element, env, *program):
    """The arguments of the command that configures the build, if it uses the program."""
    for command in element["commands"]:
        command = re.sub(r"\$\{(\w+)\}", lambda m: env.get(m[1], ""), command)
        for line in command.replace("\\\n", " ").splitlines():
            if line.split()[:len(program)] == list(program):
                return shlex.split(line)[len(program):]
    return None


def convert_cmake(arguments, env, flags, root):
    defines = []
    for argument in arguments:
        if argument.startswith("-D"):
            name, _, value = argument[2:].partition("=")
            name = name.partition(":")[0]
            # The options of compilers are up to Bazel.
            if name != "CMAKE_BUILD_TYPE" and "_FLAGS" not in name:
                defines += ["--cmake-define", "%s=%s" % (name, value)]
    # Bazel links cc_library() statically, so convert what CMake does for that.
    run(["convert-element-cmake", "--source-root", root, "--cmake-define", "BUILD_SHARED_LIBS=OFF"] + defines + flags + [
        "--prefix-dir", SYSROOT + "/usr",
        "--out-bundle-dir", "conversion/prefix/usr",
        "--out-exports", "conversion/exports.json",
    ], "convert.log", env=env)


def convert_meson(arguments, env, flags, root):
    run(["convert-element-meson", "--source-root", root, "--meson-args",
         " ".join(a for a in arguments if a.startswith("-"))] + flags, "convert.log", env=env)


def convert_built(element, env, flags, root):
    directory, install = element["directory"], element["install-root"]
    commands = element["commands"]
    # Libtool may link once more to install. That's of no interest.
    count = next((i for i, c in enumerate(commands) if install in c), len(commands))
    script = ["bash", "-ec", 'for command; do bash -ec "$command"; done', "bash"]
    before = set(all_files(root))
    run(["build-tracer", "--out", "/tmp/trace.log", "--source-root", root, "--"] + script + commands[:count],
        "build.log", cwd=directory, env=env)
    run(script + commands[count:], "build.log", cwd=directory, env=env)
    run(["convert-element-trace", "--trace", "/tmp/trace.log", "--built-tree", root, "--install-root", install,
         "--out-exports", "conversion/exports.json"] + flags, "convert.log", env=env)
    delete_built(root, before)


def delete_built(root, before):
    """Leaves only generated files that converted targets may need, such as headers."""
    created = [f for f in all_files(root) if f not in before]
    for path in created:
        if not os.path.islink(path):
            with open(path, "rb") as f:
                binary = f.read(8).startswith((b"\x7fELF", b"!<arch>\n"))
            if binary or LEFTOVERS.fullmatch(os.path.basename(path)):
                os.unlink(path)
    for path in created:
        if os.path.islink(path) and not os.path.exists(path):
            os.unlink(path)


def adjust_build_file():
    with open("build/BUILD.bazel", encoding="utf-8") as f:
        # These only make sense in the main repository.
        lines = [l for l in f if not l.startswith("# gazelle:cc_search ")]
    adjust.use_rootfs(lines)
    with open("build/BUILD.bazel", "w", encoding="utf-8") as f:
        f.writelines(lines)
    compact.compact("build")


def adjust_exports(options):
    """Has labels refer to this repository, instead of a package in the main one."""
    path = "conversion/exports.json"
    elements = []
    if os.path.exists(path):
        with open(path, encoding="utf-8") as f:
            elements = json.load(f)["elements"]
    for element in elements:
        element["name"] = options["repository"]
        for export in element.get("exports", ()):
            prefix = "//%s:" % options["package_path"]
            label = export["bazel_label"]
            if not label.startswith(prefix):
                sys.exit("Unexpected label: " + label)
            export["bazel_label"] = "@%s//:%s" % (options["repository"], label.removeprefix(prefix))
    with open(path, "w", encoding="utf-8") as f:
        json.dump({"version": 1, "elements": elements}, f, indent=1)


def main():
    with open(sys.argv[1], encoding="utf-8") as f:
        options = json.load(f)
    element = options["element"]
    root = element["build-root"]
    os.umask(0o022)
    stage_sources(element, options, sys.argv[2], "build")
    adjust.delete_build_files("build")
    merge_dependencies(options["dependencies"])
    provide_tools()

    env = environment(element)
    flags = [
        "--bazel-package-path", options["package_path"],
        "--imports-manifest", os.path.abspath("conversion/imports.json"),
        "--out-build", os.path.abspath("build/BUILD.bazel"),
    ]
    cmake = configure_arguments(element, env, "cmake")
    meson = configure_arguments(element, env, "meson", "setup")
    if cmake is not None:
        convert_cmake(cmake, env, flags, root)
    elif meson is not None:
        convert_meson(meson, env, flags, root)
    else:
        convert_built(element, env, flags, root)
    adjust_build_file()
    adjust_exports(options)

    shutil.rmtree("build/.git", ignore_errors=True)
    for name in os.listdir("build"):
        os.rename("build/" + name, name)
    os.rmdir("build")


if __name__ == "__main__":
    main()
