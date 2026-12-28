"""Converts an element by asking its build system what it would build.

    introspect.py <converter> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]

The sources are those that narrow.py stages. This runs the commands of the element in the sandbox that build_element.py
describes, but with the converter in place of the build system. That thereby
gets the same arguments, environment and dependencies. Commands stop once it is
done, so nothing gets compiled.

The output is a directory that contains:

    build_files.json    contents of BUILD files, by their directory
    report.json         "targets" that the build system would build, "exports" in the
                        format of an imports manifest, and the "headers" that get used:
                        names of the elements that these are from
    failure.json        why the element can't be converted, instead of the others

Labels refer to dependencies by names that all converted elements provide, so
none of these need to be converted first: library_<name>, and installed_headers.
"""

import collections
import json
import os
import re
import shlex
import shutil
import sys

import build_element

# Inside of the sandbox.
DIRECTORY = "/tmp/introspection"

# What build systems get replaced by. They still have to do anything else.
CARGO = """\
#!/bin/sh
for argument; do
    case "$argument" in
    build|b|install)
        # Commands may continue after a failure. The first conversion counts.
        [ -e {0}/status ] && exit 113
        {0}/convert-element-cargo --cargo={1} --source-root={2} --directory="$PWD" --out-root={0}/files \\
            --out-report={0}/report.json --out-failure={0}/failure.json -- "$@" 2> {0}/log
        echo $? > {0}/status
        cat {0}/log >&2
        exit 113
        ;;
    -*|+*) ;;
    *) break ;;
    esac
done
exec {1} "$@"
"""

CMAKE = """\
#!/bin/sh
for argument; do
    case "$argument" in
    --build|--install|--version|--help*|--find-package|-E|-N|-P) exec {1} "$@" ;;
    esac
done
[ -e {0}/status ] && exit 113
# The converter runs CMake itself.
PATH="${{PATH#{0}/bin:}}"
{0}/convert-element-cmake --element-source-root={2} --bazel-package-path={3} --imports-manifest={0}/imports.json \\
    --allow-cmake-version-mismatch --cmake-script-bake --detect-fused-sources --split-packages \\
    --out-build={0}/files/BUILD.bazel --out-config-settings={0}/files/config/BUILD.bazel \\
    --out-exports={0}/exports.json --out-failure={0}/failure.json -- "$@" 2> {0}/log
echo $? > {0}/status
cat {0}/log >&2
exit 113
"""

MESON = """\
#!/bin/sh
for argument; do
    case "$argument" in
    setup)
        [ -e {0}/status ] && exit 113
        # The converter runs Meson itself.
        PATH="${{PATH#{0}/bin:}}"
        {0}/convert-element-meson --element-source-root={2} --bazel-package-path={3} --imports-manifest={0}/imports.json \\
            --out-build={0}/files/BUILD.bazel --out-exports={0}/exports.json --out-report={0}/report.json \\
            --out-failure={0}/failure.json -- "$@" 2> {0}/log
        echo $? > {0}/status
        cat {0}/log >&2
        exit 113
        ;;
    -*) ;;
    *) break ;;
    esac
done
exec {1} "$@"
"""

PYPROJECT = """\
#!/bin/sh
for argument; do
    case "$argument" in
    -mbuild|build)
        [ -e {0}/status ] && exit 113
        # The project is the last argument.
        for directory; do :; done
        directory="$(cd "$directory" && pwd)"
        relative="${{directory#{2}}}"
        {0}/convert-element-pyproject --python={1} --source-root="$directory" --imports-manifest={0}/imports.json \\
            --out-build="{0}/files$relative/BUILD.bazel" --out-report={0}/report.json \\
            --out-failure={0}/failure.json 2> {0}/log
        echo $? > {0}/status
        cat {0}/log >&2
        exit 113
        ;;
    -*) ;;
    *) break ;;
    esac
done
exec {1} "$@"
"""

WRAPPERS = {
    "convert-element-cargo": ("cargo", CARGO),
    "convert-element-cmake": ("cmake", CMAKE),
    "convert-element-meson": ("meson", MESON),
    "convert-element-pyproject": ("python", PYPROJECT),
}

LIBRARY = re.compile(r"(?:.*/)?lib([^/]+?)\.(?:a|so(?:\.[^/]*)?)")
DISTRIBUTION = re.compile(r"usr/lib/python[^/]+/site-packages/([^/]+)-[^-/]+\.(?:dist|egg)-info(?:/METADATA|/PKG-INFO)?")
INCLUDE = re.compile(rb"^[ \t]*#[ \t]*(?:include|include_next|import)[ \t]*[<\"]([^>\"\n]+)[>\"]", re.M)
CODE = re.compile(r".*\.([chS]|cc|cpp|cxx|c\+\+|C|H|hh|hpp|hxx|h\+\+|inc|inl|ipp|tcc|in|cmake|m|mm)")


class Dependencies:
    """What the elements in the sandbox provide."""

    def __init__(self, build, repositories):
        self.stage = build.stage
        self.repositories = repositories
        self.libraries = collections.defaultdict(lambda: collections.defaultdict(list))
        self.headers = {}
        self.roots = collections.defaultdict(set)
        self.modules = collections.defaultdict(set)
        self.distributions = collections.defaultdict(set)
        for location, names in build.spec["layout"]:
            for name in names:
                if name in repositories:
                    self.add(name, location.rstrip("/") + "/", build.artifacts[name])

    def add(self, name, prefix, artifact):
        files = list(artifact.files())
        # Links may refer to files of other elements, which provide these.
        targets = set(files) | set(artifact.links)
        for path in files + list(artifact.links):
            library = LIBRARY.fullmatch(path)
            if library and not re.search(r"/(debug|gconv)/", path):
                self.libraries[name][library[1]].append(prefix + path)
            elif re.match(r"usr/(lib/.*/)?include/", path) or re.match(r"usr/lib/.*\.h$", path):
                self.headers[prefix + path] = name
            distribution = DISTRIBUTION.fullmatch(path)
            if distribution:
                self.distributions[name].add(re.sub(r"[-_.]+", "-", distribution[1]).lower())
        for path in targets:
            if re.search(r"/pkgconfig/[^/]+\.pc$", path):
                self.modules[name].add(os.path.basename(path).removesuffix(".pc"))
                full = self.stage.locate(prefix + path)
                if os.path.isfile(full):
                    with open(full, encoding="utf-8", errors="replace") as f:
                        self.roots[name].update(include_directories(f.read()))

    def label(self, name, target):
        return "@%s//:%s" % (self.repositories[name], target)

    def manifest(self):
        elements = []
        for name in sorted(self.libraries.keys() | self.modules.keys() | self.distributions.keys()):
            elements.append({
                "name": self.repositories[name],
                "umbrella_label": self.label(name, "installed_headers"),
                "umbrella_include_roots": sorted(self.roots[name]),
                "pkg_config": sorted(self.modules[name]),
                "exports": [{
                    "bazel_label": self.label(name, "library_" + library),
                    "cmake_target": "%s::%s" % (self.repositories[name], library),
                    "link_libraries": [library],
                    "link_paths": sorted(paths),
                } for library, paths in sorted(self.libraries[name].items())] + [{
                    "bazel_label": self.label(name, "python_" + distribution),
                    "cmake_target": distribution,
                } for distribution in sorted(self.distributions[name])],
            })
        return {"version": 1, "elements": elements}

    def used(self, root):
        """Returns the elements with headers that code includes, also by way of other headers.

        The converter provides the ones in directories that commands list. This is
        about those that compilers find by themselves.
        """
        default = {"/usr/include", "/usr/include/x86_64-linux-gnu"}
        result, queue, seen = set(), set(), set()
        for directory, _, names in os.walk(root):
            for name in filter(CODE.fullmatch, names):
                queue |= {("", include) for include in includes("%s/%s" % (directory, name))}
        while queue:
            directory, include = queue.pop()
            for parent in default | ({directory} if directory else set()):
                path = os.path.normpath("%s/%s" % (parent, include))
                if path in seen or path not in self.headers:
                    continue
                seen.add(path)
                result.add(self.headers[path])
                queue |= {(os.path.dirname(path), other) for other in includes(self.stage.locate(path))}
        return sorted(result)


def includes(path):
    if not os.path.isfile(path):
        return set()
    with open(path, "rb") as f:
        return {match.decode(errors="replace") for match in INCLUDE.findall(f.read())}


def include_directories(contents):
    """The directories that a file of pkg-config tells to search."""
    variables = dict(re.findall(r"^[ \t]*([\w.]+)[ \t]*=[ \t]*(.*?)[ \t]*$", contents, re.M))
    for flags in re.findall(r"^[ \t]*Cflags[ \t]*:(.*)$", contents, re.M | re.I):
        for _ in range(10):
            flags = re.sub(r"\$\{([\w.]+)\}", lambda m: variables.get(m[1], ""), flags)
        for directory in re.findall(r"(?:^|\s)-I\s*(\S+)", flags):
            directory = os.path.normpath(directory.strip("\"'"))
            if directory != "/usr/include":
                yield directory


class Introspection(build_element.Build):
    def __init__(self, converter, options, *arguments):
        super().__init__(options["element"], *arguments)
        self.converter = converter
        self.options = options
        self.dependencies = None

    def run(self, command, environment, directory, wrapper=()):
        try:
            super().run(command, environment, directory, wrapper)
        except SystemExit:
            if not self.finished():
                raise

    def stage_sources(self, directory):
        root = self.stage.root + "/" + self.stage.directory(directory)
        shutil.copytree(self.sources + "/tree", root, symlinks=True, dirs_exist_ok=True)
        with open(self.sources + "/links.json", encoding="utf-8") as f:
            for path, target in json.load(f).items():
                os.makedirs(os.path.dirname("%s/%s" % (root, path)), exist_ok=True)
                os.symlink(target, "%s/%s" % (root, path))
        for path, directories, files in os.walk(root):
            for name in directories + files:
                full = os.path.join(path, name)
                if not os.path.islink(full):
                    os.utime(full, (build_element.SOURCE_TIME, build_element.SOURCE_TIME))

    def finished(self):
        return os.path.exists(self.tmp + "/introspection/status")

    def execute(self):
        spec = self.spec
        self.stage_dependencies()
        self.integrate()
        for path in ("/proc", "/dev", "/tmp", spec["directory"], spec["install-root"]):
            self.stage.directory(path)
        self.stage_sources(spec["build-root"])
        self.stage.directory(spec["directory"])
        directory = self.tmp + "/introspection"
        os.makedirs(directory + "/bin")
        shutil.copy(self.converter, directory)
        tool, script = WRAPPERS[os.path.basename(self.converter)]
        with open("%s/bin/%s" % (directory, tool), "w", encoding="utf-8") as f:
            f.write(script.format(
                DIRECTORY, "/usr/bin/" + tool, shlex.quote(spec["build-root"]), shlex.quote(self.options["package_path"])))
        os.chmod(f.name, 0o755)
        self.dependencies = Dependencies(self, self.options["repositories"])
        build_element.write(directory + "/imports.json", json.dumps(self.dependencies.manifest()))
        environment = dict(spec["public"]["environment"])
        environment["PATH"] = "%s/bin:%s" % (DIRECTORY, environment.get("PATH", "/usr/bin:/usr/sbin"))
        for command in spec["commands"]:
            self.run(command, environment, spec["directory"])
            if self.finished():
                break
        else:
            build_element.write(directory + "/failure.json", json.dumps(
                {"tier": 1, "code": "build-system-not-used", "message": "No command runs %s" % tool}))
        self.collect(directory)

    def collect(self, directory):
        if os.path.exists(directory + "/failure.json"):
            shutil.copy(directory + "/failure.json", self.output)
            return
        with open(directory + "/status", encoding="utf-8") as f:
            if f.read().strip() != "0":
                with open(directory + "/log", encoding="utf-8", errors="replace") as log:
                    message = log.read().strip()
                # The build system's messages come first.
                message = message[max(message.rfind("\nconvert-element-"), len(message) - 4000, 0):].strip()[:1000]
                build_element.write(self.output + "/failure.json", json.dumps(
                    {"tier": 2, "code": "converter-error", "message": message}, indent=1))
                return
        files, report = {}, {"exports": [], "headers": [], "targets": []}
        for name in ("report", "exports"):
            if os.path.exists("%s/%s.json" % (directory, name)):
                with open("%s/%s.json" % (directory, name), encoding="utf-8") as f:
                    report |= json.load(f)
        # Labels are for the repository of the element, not for the main one.
        prefix = re.compile(r'"//%s(?:/|(?=[:"]))' % re.escape(self.options["package_path"]))
        for path, _, names in os.walk(directory + "/files"):
            if "BUILD.bazel" in names:
                with open(path + "/BUILD.bazel", encoding="utf-8") as f:
                    files[os.path.relpath(path, directory + "/files")] = prefix.sub('"//', f.read())
        for element in report.pop("elements", ()):
            report["exports"] += element.get("exports") or ()
        if not self.converter.endswith("/convert-element-cargo"):
            report["headers"] = self.dependencies.used("%s/%s" % (
                self.stage.root, self.stage.directory(self.spec["build-root"])))
        report = json.loads(prefix.sub('"//', json.dumps(report)))
        build_element.write(self.output + "/report.json", json.dumps(report, indent=1, sort_keys=True))
        build_element.write(self.output + "/build_files.json", json.dumps(files, indent=0, sort_keys=True))


def main():
    converter, options, sources, rootfs, output, *artifacts = sys.argv[1:]
    with open(options, encoding="utf-8") as f:
        options = json.load(f)
    os.umask(0o022)
    os.makedirs(output)
    with build_element.limited_output():
        introspection = Introspection(
            converter, options, *map(os.path.abspath, (sources, "none", rootfs, output)),
            {name: build_element.Artifact(os.path.abspath(path)) for name, path in (a.split("=", 1) for a in artifacts)})
        introspection.execute()
        shutil.rmtree(introspection.tmp, ignore_errors=True)


if __name__ == "__main__":
    main()
