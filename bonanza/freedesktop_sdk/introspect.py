"""Converts an element by asking its build system what it would build.

    introspect.py <converter> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]

The sources are those that narrow.py stages. If they lack code that the project
itself reads while it builds, this fails and needs to be given all of it. This
runs the commands of the element in the sandbox that internal/bstbuild describes,
but with the converter in place of the build system. That thereby gets the same
arguments, environment and dependencies. Nothing gets compiled.

The output is a directory that contains:

    build_files.json    contents of BUILD files, by their directory
    report.json         "targets" that the build system would build, "exports" in the
                        format of an imports manifest, and the "headers" that get used:
                        names of the elements that these are from
    changed/            files that BUILD files use, of which commands before the build
                        system created or changed the content
    failure.json        why the element can't be converted, instead of the others
    sandbox.json        the names of dependencies of which an interface suffices for
                        commands that generate code
    interface/          what the element installs, if the converter can tell

An interface is an artifact in which files that need to be built are empty:

    placeholders.json   the kind of each of these files
    generated.json      labels of those that targets of the conversion write
    needed.json         libraries of the element that its shared libraries use
    uses.json           names of elements with libraries that it links
    complete            exists if the conversion has all else that is installed

It can be passed in place of the artifact of a dependency. Then dependencies
don't have to be built, nor does an edit of their code repeat conversions. Most
of what build systems do is look for files, but projects may also run programs,
or check that libraries have a function. If that involves a placeholder, the
output is just needed.json, with the names of the elements to pass artifacts of. If
that is about something that integration commands create, it has the program that does,
to list in the option "integration". See interfaces.py.

Another program takes the place of git, which is why the sources lack repositories.
The option git has these fields:

    stand_in      the program git-stand-in
    descriptions  what that needs to answer questions about a repository. If it is empty and
                  something asks one, needed.json has "git:description".
    repositories  the actual repositories, for questions that it has no answer to. Then
                  needed.json has "git:repository", and the element that has git.
    actual        whether to use git itself

Labels refer to dependencies by names that all converted elements provide, so
none of these need to be converted first: library_<name>, and installed_headers.
"""

import collections
import errno
import filecmp
import glob
import json
import os
import re
import shlex
import shutil
import struct
import sys
import traceback

import build_element
import interfaces
import narrow
from interfaces import HEADER, LIBRARY, Interface

# Others are due to the worker, so don't tell anything about the element.
PATH_ERRORS = (errno.ENOENT, errno.EEXIST, errno.ENOTDIR, errno.EISDIR)

# Inside of the sandbox.
DIRECTORY = interfaces.Build.DIRECTORY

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
    --build) [ -e {0}/status ] && exit ;;
    --install)
        if [ -e {0}/status ]; then
            mkdir -p "${{DESTDIR:?}}"
            cp -a {0}/bundle/. "$DESTDIR"
            exit
        fi
        ;;
    esac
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
    --out-exports={0}/exports.json --out-failure={0}/failure.json --out-configure-log={0}/configure-log \\
    --out-install-dir={0}/bundle --out-install-report={0}/bundle.json -- "$@" 2> {0}/log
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
            --out-failure={0}/failure.json --out-log={0}/configure-log --out-bundle-dir={0}/bundle -- "$@" 2> {0}/log
        echo $? > {0}/status
        cat {0}/log >&2
        exit 113
        ;;
    install)
        [ -e {0}/status ] || break
        mkdir -p "${{DESTDIR:?}}"
        cp -a {0}/bundle/. "$DESTDIR"
        exit
        ;;
    -*) ;;
    *) break ;;
    esac
done
[ -e {0}/status ] && exit
exec {1} "$@"
"""

# There is nothing to build once the project is converted.
NINJA = """\
#!/bin/sh
[ -e {0}/status ] || exec {1} "$@"
for argument; do
    [ "$argument" = install ] && exec {0}/bin/meson install
done
exit 0
"""

# Checks can use a library in a way for which it needs to be the real one.
LINKER = """\
#!/bin/sh
/usr/bin/{1} "$@" && exit
status=$?
printf '%s\\n' "$@" >> {0}/failed_links
exit $status
"""

PYPROJECT = """\
#!/bin/sh
for argument; do
    case "$argument" in
    -mbuild|build)
        # The project is the last argument.
        for directory; do
            [ "$previous" = --outdir ] && output="$directory"
            previous="$directory"
        done
        directory="$(cd "$directory" && pwd)"
        relative="${{directory#{2}}}"
        files={0}/files report={0}/report.json failure={0}/failure.json status={0}/status
        if [ -e $status ]; then
            # Elements may have several projects. Only the first gets converted.
            [ -e $report ] || exit 113
            files={0}/more report="$(mktemp {0}/report.XXXXXX)" failure={0}/ignored status=/dev/null
        fi
        rm -rf {0}/bundle
        {0}/convert-element-pyproject --python={1} --source-root="$directory" --imports-manifest={0}/imports.json \\
            --out-build="$files$relative/BUILD.bazel" --out-report="$report" --out-wheel-dir={0}/bundle \\
            --out-failure=$failure 2> {0}/log
        result=$?
        echo $result > $status
        cat {0}/log >&2
        [ $result = 0 ] || exit 113
        output="${{output:-$directory/dist}}"
        mkdir -p "$output" && mv {0}/bundle/*.whl "$output" && exit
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

WORD = re.compile(r"[\w.+-]+")
HEADERS = re.compile(r"/usr/(?:lib/.*/)?include/.*|/usr/lib/.*\.h")
SCRIPT = re.compile(r".*\.(py|sh|pl|in)|[^.]+")
# These need the libraries of any dependency.
LINKING = {"cc", "gcc", "g++", "c++", "clang", "ld", "g-ir-scanner", "g-ir-compiler", "vapigen"}
LIBRARY_DIRECTORIES = ("/usr/lib/x86_64-linux-gnu", "/usr/lib")
DISTRIBUTION = re.compile(r"usr/lib/python[^/]+/site-packages/([^/]+)-[^-/]+\.(?:dist|egg)-info(?:/METADATA|/PKG-INFO)?")
INCLUDE = re.compile(rb"^[ \t]*#[ \t]*(?:include|include_next|import)[ \t]*[<\"]([^>\"\n]+)[>\"]", re.M)
CODE = re.compile(r".*\.([chS]|cc|cpp|cxx|c\+\+|C|H|hh|hpp|hxx|h\+\+|inc|inl|ipp|tcc|in|cmake|m|mm)")


def loaded_libraries(path):
    """Returns the names of libraries that a program or library loads."""
    with open(path, "rb") as f:
        data = f.read()
    # Only 64-bit programs of this architecture can run.
    if data[:6] != b"\x7fELF\x02\x01":
        return []
    offset, size, count = struct.unpack_from("<Q14xHH", data, 32)
    headers = [struct.unpack_from("<IIQQQQQQ", data, offset + i * size) for i in range(count)]
    tags = [
        struct.unpack_from("<QQ", data, begin + i)
        for kind, _, begin, _, _, length, _, _ in headers if kind == 2
        for i in range(0, length, 16)]
    # The address of the names, of which this needs the offset.
    names = next((
        value - address + begin
        for tag, value in tags if tag == 5
        for kind, _, begin, address, _, length, _, _ in headers if kind == 1 and address <= value < address + length), 0)
    return [
        data[names + value:data.index(b"\0", names + value)].decode()
        for tag, value in tags if tag == 1]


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
            elif HEADERS.fullmatch("/" + path):
                self.headers[prefix + path] = name
            distribution = DISTRIBUTION.fullmatch(path)
            if distribution:
                self.distributions[name].add(distribution_name(distribution[1]))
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
                    "bazel_label": self.label(name, distribution),
                    "cmake_target": distribution.removeprefix("python_"),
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


def distribution_name(name):
    """The name of the target for a Python package."""
    return "python_" + re.sub(r"[-_.]+", "-", name).lower()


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


class Introspection(interfaces.Build):
    def __init__(self, converter, options, *arguments):
        super().__init__(options["element"], *arguments)
        self.converter = converter
        self.options = options
        self.dependencies = None
        self.git = self.directory + "/git"
        if options.get("integration"):
            self.use_integration(options["integration"])

    def run(self, command, environment, directory, wrapper=()):
        try:
            self.run_logged(command, environment, directory, wrapper)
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
        self.add_kept_sources(root)
        self.stage_git(root)
        for path, directories, files in os.walk(root):
            for name in directories + files:
                full = os.path.join(path, name)
                if not os.path.islink(full):
                    os.utime(full, (build_element.SOURCE_TIME, build_element.SOURCE_TIME))

    def stage_git(self, root):
        """Has directories with a Git repository look like that. They only have one if git needs it."""
        git = self.options["git"]
        with open(self.sources + "/repositories.json", encoding="utf-8") as f:
            for path in json.load(f):
                os.makedirs("%s/%s/.git" % (root, path), exist_ok=True)
        if git["repositories"]:
            shutil.copytree(git["repositories"], root, dirs_exist_ok=True)
            for path in narrow.repositories(root):
                # Bonanza does not preserve empty directories.
                for name in ("refs/heads", "refs/tags", "objects/info", "objects/pack"):
                    os.makedirs("%s/%s/.git/%s" % (root, path, name), exist_ok=True)
        elif git["descriptions"]:
            # Some build systems read this without git.
            with open(git["descriptions"], encoding="utf-8") as f:
                for path, repository in json.load(f).items():
                    build_element.write("%s/%s/.git/HEAD" % (root, path), repository["commits"][0]["hash"] + "\n")

    def use_git_stand_in(self):
        """Has git-stand-in take the place of git, unless that couldn't answer a question before."""
        git, replaced = self.options["git"], False
        if git["actual"]:
            return
        os.mkdir(self.git)
        shutil.copy(git["stand_in"], self.git + "/git-stand-in")
        build_element.write(self.git + "/sources", self.spec["build-root"])
        if git["descriptions"]:
            shutil.copy(git["descriptions"], self.git + "/descriptions.json")
        for directory in self.TOOL_DIRECTORIES:
            path = self.stage.locate(directory + "/git")
            if os.path.lexists(path) and not (os.path.islink(path) and os.readlink(path).startswith(DIRECTORY)):
                os.unlink(path)
                os.symlink(DIRECTORY + "/git/git-stand-in", path)
                replaced = True
        root = "%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"]))
        if replaced and not git["descriptions"] and narrow.repositories(root) and narrow.uses_git(root):
            # Don't wait until something does.
            build_element.write(self.git + "/unanswered", json.dumps({"needs": "description"}) + "\n")
            sys.exit("The sources mention Git")

    def git_needed(self):
        """Returns what to report for questions that git-stand-in couldn't answer."""
        if not os.path.exists(self.git + "/unanswered"):
            return set()
        with open(self.git + "/unanswered", encoding="utf-8") as f:
            questions = [json.loads(line) for line in f]
        for question in questions:
            if "argv" in question:
                build_element.log("git %s: %s" % (shlex.join(question["argv"]), question["reason"]))
        return {interfaces.GIT + question["needs"] for question in questions}

    def add_kept_sources(self, root):
        """For dry_run.py, which can tell which code it needs."""

    def finished(self):
        return os.path.exists(self.directory + "/status")

    def execute(self):
        directory = self.directory
        os.mkdir(directory + "/bin")
        os.mkdir(directory + "/ld")
        try:
            self.convert(directory)
        except SystemExit:
            # That may be due to a placeholder.
            if not self.report_needed(directory):
                raise
            return
        if self.report_needed(directory):
            return
        self.collect(directory)
        if os.path.exists(directory + "/bundle") and not os.path.exists(self.output + "/failure.json"):
            self.install(directory)

    def stage_for_commands(self):
        """Stages all that commands need."""
        spec = self.spec
        self.stage_dependencies()
        self.stage_placeholders()
        self.integrate()
        for path in ("/proc", "/dev", "/tmp", spec["directory"], spec["install-root"]):
            self.stage.directory(path)
        self.stage_sources(spec["build-root"])
        self.stage.directory(spec["directory"])
        self.use_git_stand_in()

    def convert(self, directory):
        spec = self.spec
        self.stage_for_commands()
        shutil.copy(self.converter, directory)
        tool, script = WRAPPERS[os.path.basename(self.converter)]
        interfaces.write_program(directory + "/bin/" + tool, script.format(
            DIRECTORY, "/usr/bin/" + tool, shlex.quote(spec["build-root"]), shlex.quote(self.options["package_path"])))
        self.wrap_linkers(directory)
        self.dependencies = Dependencies(self, self.options["repositories"])
        build_element.write(directory + "/imports.json", json.dumps(self.dependencies.manifest()))
        self.environment = dict(spec["public"]["environment"])
        self.environment["PATH"] = "%s/bin:%s" % (DIRECTORY, self.environment.get("PATH", "/usr/bin:/usr/sbin"))
        self.commands = collections.deque(spec["commands"])
        while self.commands:
            self.run(self.commands.popleft(), self.environment | {"COMPILER_PATH": DIRECTORY + "/ld"}, spec["directory"])
            if self.finished():
                break
        else:
            build_element.write(directory + "/failure.json", json.dumps(
                {"tier": 1, "code": "build-system-not-used", "message": "No command runs %s" % tool}))

    def wrap_linkers(self, directory):
        """Has linkers tell what they failed to link, if compilers look for them in the directory ld."""
        for linker in ("ld", "ld.bfd", "ld.gold", "ld.lld"):
            if os.path.exists(self.stage.locate("/usr/bin/" + linker)):
                interfaces.write_program("%s/ld/%s" % (directory, linker), LINKER.format(DIRECTORY, linker))

    def collect_messages(self, others=()):
        """Has the messages of failures where report_needed() looks for them.

        These are the logs of configure scripts, and others that this gets the path and
        destination of."""
        root = "%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"]))
        logs = [(path + "/config.log", "configure-log") for path, _, names in os.walk(root) if "config.log" in names]
        for source, destination in [*others, *logs]:
            if os.path.exists(source):
                with open(source, "rb") as f, open("%s/%s" % (self.directory, destination), "ab") as g:
                    shutil.copyfileobj(f, g)

    def report_needed(self, directory):
        """Writes which elements need to be built, as placeholders don't suffice."""
        elements, libraries = self.used() | self.git_needed(), self.libraries()
        if os.path.exists(directory + "/failed_links"):
            with open(directory + "/failed_links", encoding="utf-8", errors="replace") as f:
                for argument in f.read().split("\n"):
                    if argument.startswith("-l:"):
                        elements |= libraries[argument[3:]]
                    elif argument.startswith("-l"):
                        elements |= libraries["lib%s.so" % argument[2:]] | libraries["lib%s.a" % argument[2:]]
                    else:
                        elements |= libraries[os.path.basename(argument)]
        for name in ("configure-log", "log"):
            if os.path.exists("%s/%s" % (directory, name)):
                with open("%s/%s" % (directory, name), encoding="utf-8", errors="replace") as f:
                    elements.update(re.findall(r"#error %s(\S+)" % HEADER, f.read()))
        if elements:
            self.write_needed(elements)
        return bool(elements)

    def install(self, directory):
        """Runs the other commands, which install the bundle and may alter it."""
        spec = self.spec
        interfaces.write_program(directory + "/bin/ninja", NINJA.format(DIRECTORY, "/usr/bin/ninja"))
        try:
            for command in self.commands:
                build_element.Build.run(
                    self, command, self.environment, spec["directory"], self.track_marked() if self.integrated else ())
        except SystemExit as error:
            print("There is no interface: %s" % error, file=sys.stderr)
            return
        self.stage.resolved = {"": ""}
        if self.report_copied():
            return
        output, self.output = self.output, self.output + "/interface"
        self.collect_installed()
        if os.path.exists(directory + "/bundle.json"):
            with open(directory + "/bundle.json", encoding="utf-8") as f:
                bundle = json.load(f)
        else:
            bundle = {"placeholders": {}, "generated": {}, "needed": {}}
            for path in glob.glob(directory + "/report.*"):
                with open(path, encoding="utf-8") as f:
                    report = json.load(f)
                for name, items in bundle.items():
                    items.update(report["bundle"][name])
        with open(output + "/build_files.json", encoding="utf-8") as f:
            build_files = json.load(f)
        outputs = self.outputs(build_files)
        # Commands may have moved files.
        kinds = {os.path.basename(path): (path, kind) for path, kind in bundle["placeholders"].items()}
        placeholders, generated, moved = {}, {}, {}
        has_code = os.path.exists(self.sources + "/has_code")
        for path in build_element.Artifact(self.output).files():
            full = "%s/files/%s" % (self.output, path)
            if not has_code and narrow.CODE.fullmatch(os.path.basename(path)) and not path.startswith("usr/lib/debug/"):
                # Only a part of it is left.
                os.truncate(full, 0)
                placeholders[path] = "file"
                continue
            original, kind = kinds.get(os.path.basename(path), (None, None))
            if kind and not os.path.getsize(full):
                placeholders[path] = kind
                moved[original] = path
                if bundle["generated"].get(original) in outputs:
                    generated[path] = outputs[bundle["generated"][original]]
        self.finish_interface(placeholders, generated, {
            moved[path]: [moved[other] for other in others if other in moved]
            for path, others in bundle["needed"].items() if path in moved
        }, build_files)
        self.output = output

    def report_copied(self):
        """The same as report_needed(), for commands that install what integration commands create."""
        root = "%s/%s" % (self.stage.root, self.stage.directory(self.spec["install-root"]))
        copied = {
            self.integration_placeholder(os.path.join(directory, name))
            for directory, _, names in os.walk(root) for name in names} - {None} if self.integrated else set()
        # These commands can also read one.
        copied |= {name for name in self.used() if name.startswith(interfaces.INTEGRATION)}
        if copied:
            self.write_needed(copied)
        return bool(copied)

    def collect_installed(self):
        """Moves what got installed to the output."""
        os.mkdir(self.output)
        super().collect("%s/%s" % (self.stage.root, self.stage.directory(self.spec["install-root"])))
        build_element.write(self.output + "/public.json", json.dumps(self.spec["public"], indent=0, sort_keys=True))

    def finish_interface(self, placeholders, generated, needed, build_files):
        """Adds what makes the output an interface, other than what got installed."""
        for name, value in (("placeholders", placeholders), ("generated", generated), ("needed", needed)):
            build_element.write("%s/%s.json" % (self.output, name), json.dumps(value, indent=0, sort_keys=True))
        repositories = set(re.findall(r"@(bst_\w+)//:library_", "".join(build_files.values())))
        build_element.write(self.output + "/uses.json", json.dumps(sorted(
            name for name, repository in self.options["repositories"].items() if repository in repositories)))
        if self.is_complete(placeholders, generated, build_files.get(".", "")):
            build_element.write(self.output + "/complete", "")

    @staticmethod
    def outputs(build_files):
        """Returns the labels of files that rules write, by path."""
        result = {}
        for package, text in build_files.items():
            package = "" if package == "." else package
            for rule in re.findall(r"^genrule\(.*?^\)", text, re.M | re.S):
                outs = re.search(r"^    outs = \[(.*?)\]", rule, re.M | re.S)
                for name in re.findall(r'"([^"]+)"', outs[1]) if outs else ():
                    result[os.path.normpath("%s/%s" % (package or ".", name))] = "//%s:%s" % (package, name)
        return result

    def is_complete(self, placeholders, generated, build_file):
        """Whether elements that use this one can be compiled without its artifact."""
        # These use Python packages as installed, unless there is a target for each.
        converted = all(
            '"%s"' % distribution_name(match[1]) in build_file
            for match in map(DISTRIBUTION.fullmatch, build_element.Artifact(self.output).files()) if match)
        return not any(
            "/site-packages/" in path and not converted or
            re.match(r"usr/(include|lib)/.*\.(h|hh|hpp|hxx|inc)$", path) and path not in generated
            for path in placeholders)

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
        self.collect_changed(files)
        report.pop("bundle", None)
        for element in report.pop("elements", ()):
            report["exports"] += element.get("exports") or ()
        report["headers"] = self.used_headers()
        report = json.loads(prefix.sub('"//', json.dumps(report)))
        build_element.write(self.output + "/report.json", json.dumps(report, indent=1, sort_keys=True))
        build_element.write(self.output + "/build_files.json", json.dumps(files, indent=0, sort_keys=True))
        build_element.write(self.output + "/sandbox.json", json.dumps(self.sufficing("\n".join(files.values()))))

    def used_headers(self):
        """Names of elements with headers that the targets need, but don't refer to."""
        if self.converter.endswith("/convert-element-cargo"):
            return []
        return self.dependencies.used("%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"])))

    def collect_changed(self, build_files):
        """Copies the files that targets use, but that aren't like this in the sources."""
        root = "%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"]))
        for package, text in build_files.items():
            written = set()
            for attribute in re.findall(r"^    (?:name|out|outs) = (\[.*?\]|.*?),$", text, re.M | re.S):
                written.update(re.findall(r'"([^"\n]+)"', attribute))
            for name in set(re.findall(r'"([^"\n]+)"', text)) - written:
                path = os.path.normpath("%s/%s" % (package, name))
                full, source = "%s/%s" % (root, path), self.original(path)
                if path.startswith("../") or not os.path.isfile(full) or os.path.islink(full) or os.path.islink(source):
                    continue
                if os.path.exists(source):
                    if filecmp.cmp(full, source, False):
                        continue
                    # Not all is left of the code in sources, so changes to that can't be
                    # used, unless all of it got generated again.
                    if self.lacks_code(path, full):
                        continue
                destination = "%s/changed/%s" % (self.output, path)
                os.makedirs(os.path.dirname(destination), exist_ok=True)
                shutil.copy(full, destination)

    def original(self, path):
        """Returns where a source file is as it was."""
        return "%s/tree/%s" % (self.sources, path)

    def lacks_code(self, path, full):
        """Returns whether not all of a source file that commands changed is there."""
        with open(full, "rb") as f:
            return narrow.CODE.fullmatch(path) and not narrow.GENERATED.match(f.read(1000))

    def words(self, rules):
        """Returns all words that could be names of programs which rules run."""
        words = set()
        for rule in rules:
            words.update(WORD.findall(rule))
        # Scripts may run others.
        for path, _, names in os.walk("%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"]))):
            for name in names:
                full = "%s/%s" % (path, name)
                if SCRIPT.fullmatch(name) and os.path.isfile(full) and not os.path.islink(full):
                    with open(full, encoding="utf-8", errors="replace") as f:
                        words.update(WORD.findall(f.read()))
        return words

    def sufficing(self, text):
        """Names of elements of which the commands in build files don't need anything that has to be built."""
        interfaces = {name for name, artifact in self.artifacts.items() if isinstance(artifact, Interface)}
        rules = re.findall(r"^genrule\(.*?^\)", text, re.M | re.S)
        if not interfaces or not rules:
            return sorted(interfaces)
        if any(LINKING.intersection(WORD.findall(rule)) for rule in rules):
            return []
        words = self.words(rules)
        # Scripts may import any module, also by way of others.
        needed = {
            name for name, path, kind in self.placeholders()
            if os.path.basename(path) in words or "/site-packages/" in path and kind != "file"}
        # What programs load, including modules of the interpreters.
        libraries = {}
        for name in interfaces:
            for path in [*self.artifacts[name].placeholders, *self.artifacts[name].links]:
                libraries.setdefault(os.path.basename(path), name)
        directory = "%s/%s" % (self.stage.root, self.stage.directory("/usr/bin"))
        queue = ["%s/%s" % (directory, name) for name in os.listdir(directory) if name in words]
        queue += glob.glob("%s/%s/python3*/lib-dynload/*.so" % (self.stage.root, self.stage.directory("/usr/lib")))
        seen = set()
        while queue:
            path = queue.pop()
            if not os.path.isfile(path):
                continue
            for library in loaded_libraries(path):
                if library in libraries:
                    needed.add(libraries[library])
                elif library not in seen:
                    seen.add(library)
                    queue += [self.stage.locate("%s/%s" % (d, library)) for d in LIBRARY_DIRECTORIES]
        # Their own libraries need to exist as well.
        queue = list(needed)
        while queue:
            for name in self.artifacts[queue.pop()].uses:
                if name in interfaces and name not in needed:
                    needed.add(name)
                    queue.append(name)
        return sorted(interfaces - needed)


def main(introspection=Introspection):
    """Converts an element with a class like that of this module."""
    converter, options, sources, rootfs, output, *artifacts = sys.argv[1:]
    with open(options, encoding="utf-8") as f:
        options = json.load(f)
    os.umask(0o022)
    os.makedirs(output)
    with build_element.limited_output():
        introspected = introspection(
            converter, options, *map(os.path.abspath, (sources, rootfs, output)),
            interfaces.load_all(artifacts))
        try:
            introspected.execute()
        except (Exception, SystemExit) as error:
            if isinstance(error, OSError) and error.errno not in PATH_ERRORS:
                raise
            # A command that runs before the build system failed, or this script.
            # Dependents should not depend on that, so treat it like a refusal.
            traceback.print_exc()
            shutil.rmtree(output)
            os.makedirs(output)
            build_element.write(output + "/failure.json", json.dumps(
                {"tier": 2, "code": "introspection-error", "message": str(error)[-1000:]}, indent=1))
        shutil.rmtree(introspected.tmp, ignore_errors=True)


if __name__ == "__main__":
    main()
