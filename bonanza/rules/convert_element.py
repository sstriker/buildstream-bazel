"""Converts a BuildStream element: convert_element.py <options.json> <build_element.py>

Runs inside of the rootfs, with the repository as the current directory, which
is empty. Writes:

    BUILD.bazel                rules for the element's sources, which are next to it
    conversion/exports.json    labels of the libraries that the element installs
    conversion/installed       the headers that it installs
    conversion/report.json     what became of the libraries and programs

The converter for the build system of the element has run already if there is
one, as described in introspect.py. For other elements, conversion is based on a
recording of their own commands, as described in record.py. Elements that don't
compile anything only provide what they install.
"""

import glob
import json
import os
import re
import shlex
import shutil
import subprocess
import sys

import adjust
import compact

EXPORTS = "conversion/exports.json"
INSTALLED = "conversion/installed"
REPORT = "conversion/report.json"

# Written by build systems, and of no use to the converted project.
LEFTOVERS = re.compile(r".*\.(l?o|l?a|d|P?lo|Po|Plo|status|rmeta)|config\.log|config\.cache|\.ninja_\w+")


def run(command, **kwargs):
    with open("conversion/log", "ab") as f:
        f.write(("+ %s\n" % shlex.join(command)).encode())
        f.flush()
        status = subprocess.run(command, stdin=subprocess.DEVNULL, stdout=f, stderr=subprocess.STDOUT, **kwargs).returncode
    if status:
        with open("conversion/log", errors="replace") as f:
            sys.stderr.write(f.read()[-8000:])
        sys.exit("Command failed with exit code %d" % status)


def load(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def write(path, value):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        if isinstance(value, str):
            f.write(value)
        else:
            json.dump(value, f, indent=1, sort_keys=True)


class Artifact:
    """What an element installs, as written by build_element.py."""

    def __init__(self, path):
        self.root = path + "/files"
        self.links = load(path + "/tree.json")["links"]
        # If this is an interface, in the format of introspect.py.
        self.placeholders, self.generated, self.needed = (
            load("%s/%s.json" % (path, name)) if os.path.exists("%s/%s.json" % (path, name)) else {}
            for name in ("placeholders", "generated", "needed"))
        self.files = {}
        for directory, _, names in os.walk(self.root):
            relative = directory[len(self.root) + 1:]
            for name in names:
                self.files["%s/%s" % (relative, name) if relative else name] = ""

    def resolve(self, path):
        """Follows symlinks, and returns None if another element has the file."""
        for _ in range(40):
            if path in self.files:
                return path
            parts = path.split("/")
            for i in range(len(parts), 0, -1):
                link = "/".join(parts[:i])
                if link in self.links:
                    path = os.path.normpath(os.path.join(
                        "/", os.path.dirname(link), self.links[link], *parts[i:])).lstrip("/")
                    break
            else:
                return None
        return None

    def headers(self):
        for path in [*self.files, *self.links]:
            if is_header(path) and self.resolve(path) and self.resolve(path) not in self.placeholders:
                yield path, "%s/%s" % (self.root, self.resolve(path))

    def include_directories(self):
        """Directories that pkg-config tells users of the element to search."""
        installed = {os.path.dirname(path) for path, _ in self.headers()}
        result = []
        for path in sorted(p for p in self.files if re.search(r"/pkgconfig/[^/]+\.pc$", p)):
            with open("%s/%s" % (self.root, path), encoding="utf-8", errors="replace") as f:
                contents = f.read()
            variables = dict(re.findall(r"^[ \t]*([\w.]+)[ \t]*=[ \t]*(.*?)[ \t]*$", contents, re.M))
            for flags in re.findall(r"^[ \t]*Cflags[ \t]*:(.*)$", contents, re.M | re.I):
                for _ in range(10):
                    flags = re.sub(r"\$\{([\w.]+)\}", lambda m: variables.get(m[1], ""), flags)
                for directory in re.findall(r"(?:^|\s)-I\s*(\S+)", flags):
                    directory = os.path.normpath(directory.strip("\"'")).lstrip("/")
                    if directory in result or not any((d + "/").startswith(directory + "/") for d in installed):
                        continue
                    result.append(directory)
        return result

    def libraries(self):
        """Maps the paths of libraries to those of the files that they refer to."""
        result = {}
        for path in [*self.files, *self.links]:
            if library_name(path) and not re.search(r"/(debug|gconv)/", path):
                resolved = self.resolve(path)
                if resolved:
                    result[path] = resolved
        return result


def is_header(path):
    # Debug information comes with copies of sources, including headers. Nothing
    # compiles against those, and there are too many to list them in a BUILD file.
    if re.match(r"/?usr/(lib|src)/debug/", path):
        return False
    # Perl installs headers for its extensions in another directory.
    return "/include/" in path or re.match(r"/?usr/lib/.*\.h$", path)


def library_name(path):
    match = re.fullmatch(r"(?:.*/)?lib([^/]+?)\.(?:a|so(?:\.[^/]*)?)", path)
    return match[1] if match else None


def stage_sources(options, build_element):
    sys.path[:0] = [os.path.dirname(build_element)] + options["source_programs"]
    import build_element as driver

    class Staging(driver.Build):
        # This is inside of the rootfs already.
        def tool(self, directory, *command):
            run(list(command), cwd=directory)

    build = Staging(options["element"], options["sources"], options["project"], "", "", {})
    os.rmdir("stage")
    build.stage = driver.Tree(os.getcwd())
    build.stage_sources("")
    shutil.rmtree(".git", ignore_errors=True)


def replay_changes(recording, build_root):
    """Applies what the build did to the sources, with empty files for compiled code."""
    changes = load(recording + "/changes.json")
    for path in changes["deleted"]:
        if os.path.lexists(path):
            os.unlink(path)
    # Builds may create files by way of links to directories, like that of alsa-lib.
    copy_files(recording + "/files", lambda path: not is_below(path, changes["links"]))
    placeholders = changes["compiled"]
    for path in placeholders:
        if not os.path.exists(path):
            write(path, "")
    for path, target in changes["links"].items():
        if not os.path.lexists(path):
            directory = os.path.dirname(path) or "."
            os.makedirs(directory, exist_ok=True)
            root = build_root.rstrip("/") + "/"
            if target.startswith(root):
                target = os.path.relpath(os.path.normpath(target)[len(root):], directory)
            os.symlink(target, path)
    copy_files(recording + "/files", lambda path: not os.path.lexists(path) and is_inside(path, changes["links"]))
    return placeholders, changes


def copy_files(source, condition):
    for directory, _, names in os.walk(source):
        for name in names:
            path = os.path.relpath(os.path.join(directory, name), source)
            if condition(path):
                os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
                shutil.copyfile(os.path.join(directory, name), path)


def is_below(path, directories):
    while path := os.path.dirname(path):
        if path in directories:
            return True
    return False


def is_inside(path, links):
    """Returns whether links to directories of the project lead to a path."""
    root = os.path.realpath(".") + "/"
    while path := os.path.dirname(path):
        if path in links and not (os.path.isdir(path) and (os.path.realpath(path) + "/").startswith(root)):
            return False
    return True


def delete_leftovers(placeholders, changes, recording):
    for path in placeholders:
        if os.path.exists(path) and os.path.getsize(path) == 0:
            os.unlink(path)
    for directory, _, names in os.walk(recording + "/files"):
        for name in names:
            path = os.path.join(directory[len(recording + "/files"):].lstrip("/"), name)
            if LEFTOVERS.fullmatch(name) and os.path.lexists(path):
                os.unlink(path)
    # Links may refer to these, to each other, and to other elements.
    while True:
        dangling = [p for p in changes["links"] if os.path.islink(p) and not os.path.exists(p)]
        if not dangling:
            break
        for path in dangling:
            os.unlink(path)
    delete_absolute_links()


def delete_absolute_links():
    # Bonanza copies what these refer to, which fails for ones like /dev/null.
    for directory, directories, names in os.walk("."):
        for path in (os.path.join(directory, name) for name in directories + names):
            if os.path.islink(path) and os.path.isabs(os.readlink(path)):
                os.unlink(path)


def build_environment(options, reads):
    """In the format that convert-element-trace expects."""
    headers = []
    for name, dependency in options["dependencies"].items():
        files = {
            read: installed for read, installed in reads[name].items()
            if is_header(read) and os.path.exists("%s/%s/%s" % (dependency["path"], INSTALLED, installed))
        }
        if files:
            headers.append({
                "files": files,
                "label": "@%s//:installed_headers" % dependency["repository"],
                "root": "%s/%s" % (dependency["package_path"], INSTALLED),
            })
    return {
        "headers": headers,
        "public_headers": ":installed_headers",
        "source_root": options["element"]["build-root"],
        "system_libraries": sorted({
            name for name in map(library_name, options["system_libraries"]) if name and name not in ("c", "gcc", "gcc_s")}),
        "toolchain_copts": options["toolchain_copts"],
        "without_libc": options["without_libc"],
    }


def convert(options, artifact, recording):
    reads = load(recording + "/reads.json")
    imports = []
    for dependency in options["dependencies"].values():
        imports += load("%s/%s" % (dependency["path"], EXPORTS))["elements"]
    write("conversion/imports.json", {"version": 1, "elements": imports})
    environment = build_environment(options, reads)
    environment["installed"] = {
        path: "" if path == resolved else "/" + resolved for path, resolved in artifact.libraries().items()}
    write("conversion/environment.json", environment)
    with open("conversion/trace", "wb") as f:
        for i in range(len(options["element"]["commands"])):
            with open("%s/%d.trace" % (recording, i), "rb") as trace:
                shutil.copyfileobj(trace, f)
    run([
        "convert-element-trace",
        "--trace", "conversion/trace",
        "--built-tree", os.getcwd(),
        "--build-environment", "conversion/environment.json",
        "--imports-manifest", "conversion/imports.json",
        "--bazel-package-path", options["package_path"],
        "--out-build", "BUILD.bazel",
        "--out-exports", EXPORTS,
        "--out-report", "conversion/refused.json",
    ])


def use_introspection(directory, repository, repositories):
    """Adds the BUILD files that a converter for a build system wrote."""
    if os.path.exists(directory + "/changed"):
        shutil.copytree(directory + "/changed", ".", dirs_exist_ok=True)
    for path, content in load(directory + "/build_files.json").items():
        write(path + "/BUILD.bazel", content)
    report = load(directory + "/report.json")
    deps = ["@%s//:installed_headers" % repositories[name] for name in report["headers"]]
    for path, _, names in os.walk("."):
        if "BUILD.bazel" in names:
            with open(path + "/BUILD.bazel", encoding="utf-8") as f:
                lines = f.readlines()
            add_headers(lines, deps)
            adjust.write_headers(lines, path)
            adjust.use_sandbox(lines, "sandbox_" + repository.removeprefix("bst_"))
            write(path + "/BUILD.bazel", "".join(lines))
    targets = report["targets"] or compiled_targets()
    libraries = [e for e in report["exports"] if e.get("kind") != "executable"]
    for export in libraries:
        export["bazel_label"] = "@%s%s" % (repository, export["bazel_label"])
    return targets, libraries


def compiled_targets():
    """Labels of all libraries and programs, except for tests."""
    result = []
    for path, _, names in os.walk("."):
        if "BUILD.bazel" in names:
            with open(path + "/BUILD.bazel", encoding="utf-8") as f:
                for rule in re.split(r"^\)\n", f.read(), flags=re.M):
                    match = re.search(r'^(?:cc_(?:binary|library|shared_library)|py_library)\(\n    name = "([^"]+)"', rule, re.M)
                    # What only the package itself can use gets built if it does.
                    if match and '"manual"' not in rule and "//visibility:private" not in rule:
                        result.append("//%s:%s" % (os.path.relpath(path, ".").removeprefix("."), match[1]))
    return sorted(result)


def add_headers(lines, deps):
    """Provides the headers that elements install, which CMake finds in /usr/include."""
    begin = None
    for i, line in enumerate(lines):
        if re.match(r"cc_(binary|library|test)\(\n", line):
            begin = i
        elif line == ")\n" and begin is not None:
            missing = [d for d in deps if not any('"%s"' % d in l for l in lines[begin:i])]
            if missing:
                adjust.add_to(lines, begin, i, "deps", missing)
            begin = None


def exported_names(exports):
    return {name for element in exports for export in element.get("exports") or () for name in export.get("link_libraries") or ()}


def converted_exports(options):
    """Has labels refer to this repository, instead of a package in the main one."""
    exports = load(EXPORTS)["elements"] if os.path.exists(EXPORTS) else []
    prefix = "//%s:" % options["package_path"]
    for element in exports:
        for export in element.get("exports") or ():
            export["bazel_label"] = "@%s//:%s" % (options["repository"], export["bazel_label"].removeprefix(prefix))
    return exports


def inherited_exports(options, names):
    """Exports of the elements whose files this one consists of."""
    exports = []
    for parent in options["parents"]:
        for element in load("%s/%s" % (parent, EXPORTS))["elements"]:
            exports += [
                export for export in element.get("exports") or ()
                if names.intersection(export.get("link_libraries") or ()) and "//:installed_" not in export["bazel_label"]]
    return exports


def needed_libraries(artifact, path):
    """Returns the paths of libraries of the same element that a shared library uses."""
    by_name = {os.path.basename(link): resolved for link, resolved in artifact.libraries().items()}
    result, queue = [], [path]
    if artifact.placeholders:
        while queue:
            for other in artifact.needed.get(queue.pop(), ()):
                if other != path and other not in result:
                    result.append(other)
                    queue.append(other)
        return result
    while queue:
        dynamic = subprocess.run(
            ["readelf", "-dW", "%s/%s" % (artifact.root, queue.pop())],
            capture_output=True, encoding="utf-8", errors="replace", check=False).stdout
        for name in re.findall(r"\(NEEDED\).*\[(.*)\]", dynamic):
            other = by_name.get(name)
            if other and other != path and other not in result:
                result.append(other)
                queue.append(other)
    return result


def add_installed(options, artifact, exports, rules):
    """Provides anything that did not get converted the way in which it was installed."""
    for path, source in artifact.headers():
        destination = "%s/%s" % (INSTALLED, path)
        os.makedirs(os.path.dirname(destination), exist_ok=True)
        shutil.copyfile(source, destination)
    includes = ["%s/usr/include" % INSTALLED]
    # Compilers also search the directory of the architecture.
    includes = sorted(glob.glob(includes[0] + "/*-linux-gnu")) + includes
    for directory in artifact.include_directories():
        if "%s/%s" % (INSTALLED, directory) not in includes:
            includes.append("%s/%s" % (INSTALLED, directory))
    generated = []
    for path, output in sorted(artifact.generated.items()):
        if is_header(path):
            generated.append("%s/%s" % (INSTALLED, path))
            rules.append("""\
genrule(
    name = "installed_header_%d",
    srcs = ["%s"],
    outs = ["%s"],
    cmd = "cp $< $@",
    visibility = ["//visibility:public"],
)
""" % (len(generated), output, generated[-1]))
    rules += ["""\
installed_headers(
    name = "installed_headers",
    hdrs = glob(["%s/**"], allow_empty = True) + %s,
    includes = %s,
    root = "%s",
    visibility = ["//visibility:public"],
)
""" % (INSTALLED, json.dumps(generated), json.dumps(includes), INSTALLED)]
    known = exported_names([{"exports": exports}])
    libraries = {}
    # The linker prefers shared libraries.
    for path, resolved in sorted(artifact.libraries().items(), key=lambda i: (".so" not in i[0], i)):
        name = library_name(path)
        if name not in known and (path.endswith((".a", ".so"))) and name not in libraries:
            libraries[name] = resolved
    for name, path in sorted(libraries.items()):
        rules.append("""\
installed_library(
    name = "installed_%s",
    artifact = "%s",
    needed = %s,
    path = "%s",
    visibility = ["//visibility:public"],
)
""" % (name, options["artifact_label"], json.dumps(needed_libraries(artifact, path)), path))
        exports.append({
            "bazel_label": "@%s//:installed_%s" % (options["repository"], name),
            "cmake_target": "%s::installed_%s" % (options["repository"], name),
            "link_libraries": [name],
        })


def make_unique(exports):
    """Projects can export the same name for a static and a shared library."""
    targets = set()
    for export in exports:
        if export.get("cmake_target") in targets:
            export["cmake_target"] = export["bazel_label"].removeprefix("@")
        targets.add(export.get("cmake_target"))


def add_names(options, artifact, exports, rules):
    """Has each library that got installed, however it is provided, under a fixed name."""
    prefix = "@%s//" % options["repository"]
    labels = {}
    for export in exports:
        for name in export.get("link_libraries") or ():
            labels.setdefault(name, export["bazel_label"].replace(prefix, "//"))
    for name in sorted({library_name(path) for path in artifact.libraries()} & labels.keys()):
        rules.append("""\
alias(
    name = "library_%s",
    actual = "%s",
    visibility = ["//visibility:public"],
)
""" % (name, labels[name]))


def add_distributions(artifact, rules):
    """Provides Python packages as they were installed, unless they got converted."""
    existing = ""
    if os.path.exists("BUILD.bazel"):
        with open("BUILD.bazel", encoding="utf-8") as f:
            existing = f.read()
    # As names of dependencies in introspect.py.
    distributions = {
        "python_" + re.sub(r"[-_.]+", "-", match[2]).lower(): match[1] for match in (
            re.match(r"(usr/lib/python[^/]+/site-packages)/([^/]+)-[^-/]+\.(?:dist|egg)-info(?:/|$)", path)
            for path in artifact.files) if match}
    missing = {name: path for name, path in distributions.items() if '"%s"' % name not in existing}
    if not missing:
        return
    for path in set(missing.values()):
        for file in artifact.files:
            if file.startswith(path + "/") and "/__pycache__/" not in file:
                destination = "%s/%s" % (INSTALLED, file)
                os.makedirs(os.path.dirname(destination), exist_ok=True)
                shutil.copyfile("%s/%s" % (artifact.root, file), destination)
    for name, path in sorted(missing.items()):
        root = "%s/%s" % (INSTALLED, path)
        rules.append("""\
py_library(
    name = "%s",
    srcs = glob(["%s/**/*.py"], allow_empty = True),
    data = glob(["%s/**"], exclude = ["**/*.py"], allow_empty = True),
    imports = ["%s"],
    visibility = ["//visibility:public"],
)
""" % (name, root, root, root))


def finish_build_file(options, report, rules):
    lines = []
    if os.path.exists("BUILD.bazel"):
        with open("BUILD.bazel", encoding="utf-8") as f:
            # These only make sense in the main repository.
            lines = [l for l in f if not l.startswith("# gazelle:cc_search ")]
    text = "".join(lines)
    loads = ['load("@bonanza_rules//:installed.bzl", "installed_headers", "installed_library")\n']
    if any(rule.startswith("py_library(") for rule in rules) and '"py_library"' not in text:
        loads.append('load("@rules_python//python:defs.bzl", "py_library")\n')
    rules.append("""\
filegroup(
    name = "all_converted_targets",
    srcs = [
        "conversion/report.json",
%s    ],
    visibility = ["//visibility:public"],
)
""" % "".join('        "%s",\n' % (name if "//" in name else ":" + name) for name in report["converted"]))
    write("BUILD.bazel", "".join(loads) + text + "\n" + "\n".join(rules))
    for directory, _, names in os.walk("."):
        if "BUILD.bazel" in names:
            use_stage(options["stage"], directory + "/BUILD.bazel")
            compact.compact(directory)


def use_stage(stage, path):
    """Has Bazel pick the toolchain of the compiler that builds this element."""
    if stage:
        with open(path, encoding="utf-8") as f:
            text = f.read()
        write(path, re.sub(
            r'^((?:cc_(?:binary|library)|rust_\w+|cargo_build_script)\(\n    name = .*\n)',
            r'\1    exec_compatible_with = ["@bonanza_freedesktop_sdk//stages:%s"],\n' % stage,
            text, flags=re.M))


def main():
    options = load(sys.argv[1])
    os.umask(0o022)
    os.mkdir("conversion")
    artifact, recording = Artifact(options["artifact"]), options["recording"]
    rules, report = [], {"status": "nothing to compile", "converted": [], "refused": []}
    if options["introspection"]:
        stage_sources(options, sys.argv[2])
        adjust.delete_build_files(".")
        delete_absolute_links()
        report["converted"], exports = use_introspection(
            options["introspection"], options["repository"], options["repositories"])
        report["status"], report["converter"] = "converted", options["converter"]
        introspected = load(options["introspection"] + "/report.json")
        report["refused"] = introspected.get("refused") or []
        report["unresolved"] = introspected.get("unresolved") or []
        if report["refused"]:
            report["status"] = "partially converted"
    elif recording:
        report["converter"] = "trace"
        if options["refusal"]:
            report["refused_by_" + options["converter"]] = options["refusal"]
        stage_sources(options, sys.argv[2])
        adjust.delete_build_files(".")
        placeholders, changes = replay_changes(recording, options["element"]["build-root"])
        adjust.delete_build_files(".")
        convert(options, artifact, recording)
        delete_leftovers(placeholders, changes, recording)
        with open("BUILD.bazel", encoding="utf-8") as f:
            report["converted"] = re.findall(
                r'^(?:cc_\w+|rust_(?:binary|shared_library|static_library))\(\n    name = "((?!internal_headers")(?![^"]*_objects_\d+")[^"]+)"', f.read(), re.M)
        report["refused"] = load("conversion/refused.json")
        if report["converted"]:
            report["status"] = "partially converted" if report["refused"] else "converted"
        elif report["refused"]:
            report["status"] = "not converted"
        exports = [e for element in converted_exports(options) for e in element.get("exports") or ()]
    else:
        exports = inherited_exports(options, {library_name(p) for p in artifact.libraries()})
    add_installed(options, artifact, exports, rules)
    make_unique(exports)
    add_names(options, artifact, exports, rules)
    add_distributions(artifact, rules)
    finish_build_file(options, report, rules)
    write(EXPORTS, {"version": 1, "elements": [{"name": options["repository"], "exports": exports}]})
    write(REPORT, report)
    for name in ("environment.json", "imports.json", "refused.json", "trace"):
        if os.path.exists("conversion/" + name):
            os.unlink("conversion/" + name)


if __name__ == "__main__":
    main()
