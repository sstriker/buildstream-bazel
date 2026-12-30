"""Converts an element by running its commands, but without compiling anything.

    dry_run.py <compiler-stand-in> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]

This is for projects whose build system can't tell what it would build, which is
the case for Make, scripts, and all that Autotools generates. While these run,
compiler-stand-in takes the place of the compiler and linker. It is next to
build-tracer and convert-element-trace. The latter gets what the former records,
like it does for a recording of an actual build that record.py makes.

The input and output are those of introspect.py. The sources are the ones that
narrow.py stages, so an edit of code doesn't repeat this. The build may need some
of it though: to run a program that it compiles, or as something else than the
compiler reads it. If so, the output just has needed_sources.json, with the names
of these files. Installing a file as it is doesn't count, unless it is a header, so
the interface has a placeholder for it. The option "kept" is a directory with the ones to add. These can
use others in turn, so it can take a few attempts to know all of them. The output
always has kept.json, with the names of files for which that was done.

Libtool, which is a shell script, takes longer than anything else that compiles. So
libtool.sh does part of what it does.

The same goes for input of tools like Bison. Compiler-stand-in takes the place of
those in internal/recognize as well: these don't write actual code either. Targets
that use such files get a rule that runs the commands which create them. If there
can't be one, the output has the names of the sources that are needed to create
the actual file. Other files that commands generate are part of the output.

With the option "profile", the output has profile.json, which tells what commands
spend their time on. As that differs each time, conversions shouldn't have it.

This refuses to convert an element if a command uses compiled code in ways that
could affect what gets built: then there has to be some.
"""

import collections
import glob
import gzip
import json
import os
import re
import shutil
import subprocess

import build_element
import interfaces
import introspect
import partial_build
import record

SUBPROGRAMS = ("cc1", "cc1plus", "cc1obj", "cc1objplus", "collect2")
READ = re.compile(r'openat\(AT_FDCWD, "([^"]+)"')
EXECUTE = re.compile(r'(?:cwd:"([^"]*)" +)?execve\("[^"]*", \[(.*)\]')
ARGUMENT = re.compile(r'"((?:[^"\\]|\\.)*)"')
RECIPE = re.compile(rb"compiler-stand-in recipe ([0-9a-f]{32})")
CONVERTED = re.compile(r'^cc_\w+\(\n    name = "((?!internal_headers")(?![^"]*_objects_\d+")[^"]+)"', re.M)

# Programs that tell what is in compiled code, unless they just remove parts of it.
INSPECTS = re.compile(r"(?:.*-)?(objcopy|objdump|readelf|nm|size|strings)")
HARMLESS = re.compile(r"-S|-g|-d|--strip-\w+|--only-keep-debug|--add-gnu-debuglink=.*|--remove-section=.*")
# What compiler-stand-in writes instead of the output of a tool that generates code.
GENERATED = b"compiler-stand-in needs the contents of"
# Programs that these tools run in turn.
RUNS = {"bison": {"m4"}, "flex": {"m4"}, "help2man": {"perl"}, "lex": {"m4"}, "yacc": {"m4"}}
HEADER = re.compile(r".*\.(?:h|hh|hpp|hxx|inc)")
# Programs that do the same for any contents.
COPIES = ("cp", "gzip", "install")
# Where the settings of a script that Libtool generated end.
LIBTOOL_SETTINGS = b"\n# ### END LIBTOOL CONFIG\n"
PROGRAM_OF_PROJECT = re.compile(r"\$\(execpath :(?!generate_)")
COMPILED = re.compile(r".*\.(?:o|os|lo|a|ko|so(?:\.[\d.]+)?)")


def lines(path):
    if not os.path.exists(path):
        return []
    with open(path, encoding="utf-8", errors="surrogateescape") as f:
        return sorted(set(f.read().split("\n")) - {""})


class Refused(Exception):
    pass


class DryRun(introspect.Introspection):
    def __init__(self, *arguments):
        super().__init__(*arguments)
        self.recording = self.directory + "/recording"
        with open(self.sources + "/narrowed.json", encoding="utf-8") as f:
            self.narrowed = set(json.load(f))
        self.kept = os.path.abspath(self.options["kept"]) if self.options["kept"] else None

    @property
    def root(self):
        """Where the sources are."""
        return "%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"]))

    def add_kept_sources(self, root):
        kept = []
        for directory, _, names in os.walk(self.kept) if self.kept else ():
            for name in names:
                path = os.path.relpath(os.path.join(directory, name), self.kept)
                shutil.copyfile("%s/%s" % (self.kept, path), "%s/%s" % (root, path))
                os.utime("%s/%s" % (root, path), (build_element.SOURCE_TIME, build_element.SOURCE_TIME))
                kept.append(path)
        self.narrowed -= set(kept)
        build_element.write(self.output + "/kept.json", json.dumps(sorted(kept)))

    # Commands

    def execute(self):
        directory = self.directory
        error = None
        try:
            self.convert(directory)
        except SystemExit as e:
            error = e
        self.collect_messages(directory)
        # Either is why commands fail, but don't need to.
        needs_sources = self.report_needed_sources()
        if self.report_needed(directory) or needs_sources:
            return
        if error:
            raise error
        try:
            self.check_commands()
        except Refused as refusal:
            build_element.write(self.output + "/failure.json", json.dumps(
                {"tier": 1, "code": "compiled-code-used", "message": str(refusal)}))
            return
        self.convert_recording(directory)
        if self.report_needed_sources():
            return
        self.collect(directory)
        if not os.path.exists(self.output + "/failure.json"):
            self.write_interface()

    def convert(self, directory):
        spec = self.spec
        self.stage_dependencies()
        self.stage_placeholders()
        self.integrate()
        for path in ("/proc", "/dev", "/tmp", spec["directory"], spec["install-root"]):
            self.stage.directory(path)
        self.stage_sources(spec["build-root"])
        self.stage.directory(spec["directory"])
        os.makedirs(directory + "/ld")
        os.makedirs(directory + "/state")
        # Placeholders of libraries refer to it.
        build_element.write(directory + "/state/loaded", "")
        shutil.copy(self.converter, directory + "/stand-in")
        build_element.write(directory + "/root", spec["build-root"])
        build_element.write(directory + "/narrowed", "\n".join(sorted(self.narrowed)))
        shutil.copy(os.path.join(os.path.dirname(os.path.abspath(__file__)), "libtool.sh"), directory + "/libtool.sh")
        for name in SUBPROGRAMS:
            os.symlink("../stand-in", "%s/ld/%s" % (directory, name))
        self.wrap_linkers(directory)
        self.tools = self.stage_tools(directory)
        self.dependencies = introspect.Dependencies(self, self.options["repositories"])
        spec["environment"] = spec["public"]["environment"] | {"COMPILER_PATH": self.DIRECTORY + "/ld"}
        os.mkdir(self.recording)
        record.run_commands(self, self.sibling("build-tracer"), self.recording)

    def stage_tools(self, directory):
        """Has the stand-in take the place of tools that generate code. Returns their names."""
        tools = subprocess.run(
            [directory + "/stand-in", "--stand-in-tools"], stdout=subprocess.PIPE, check=True).stdout.decode().split()
        result = []
        for name in tools:
            path = self.stage.locate("/usr/bin/" + name)
            if not os.path.lexists(path):
                continue
            os.rename(path, path + ".actual")
            # That could be a link to one of the others.
            if os.path.islink(path + ".actual"):
                target = os.readlink(path + ".actual")
                if os.path.basename(target) in tools:
                    os.unlink(path + ".actual")
                    os.symlink(target + ".actual", path + ".actual")
            os.symlink(self.DIRECTORY + "/stand-in", path)
            result.append(name)
        return result

    def run(self, command, environment, directory, wrapper=()):
        """Records what processes do as well, if build-tracer runs the command."""
        if wrapper:
            trace = wrapper[wrapper.index("--out") + 1]
            wrapper = [*wrapper[:-1], "--out-processes", trace.removesuffix(".trace") + ".processes", wrapper[-1]]
        self.change_libtool(LIBTOOL_SETTINGS, LIBTOOL_SETTINGS + self.LIBTOOL_LINE)
        super().run(command, environment, directory, wrapper)
        self.change_libtool(self.LIBTOOL_LINE, b"")

    # Scripts that got installed may still have it.
    LIBTOOL_LINE = b"[ ! -e %s/libtool.sh ] || . %s/libtool.sh\n" % ((introspect.DIRECTORY.encode(),) * 2)

    def change_libtool(self, former, replacement):
        """Has scripts that Libtool generated use libtool.sh, or no longer do so."""
        for directory, _, names in os.walk(self.root):
            path = directory + "/libtool"
            if "libtool" in names and os.path.isfile(path) and not os.path.islink(path):
                replace_in_file(path, former, replacement)

    def collect_messages(self, directory):
        """Has the messages of failures where report_needed() looks for them."""
        logs = [directory + "/state/log"]
        for path, _, names in os.walk(self.root):
            if "config.log" in names:
                logs.append(path + "/config.log")
        for source, destination in [(log, "configure-log") for log in logs] + [(directory + "/state/failed_links", "failed_links")]:
            if os.path.exists(source):
                with open(source, "rb") as f, open("%s/%s" % (directory, destination), "ab") as g:
                    shutil.copyfileobj(f, g)

    def sibling(self, name):
        return os.path.join(os.path.dirname(self.converter), name)

    def traces(self):
        """Yields the lines of all traces, including that of a command that failed."""
        for directory in (self.recording, self.tmp):
            for path in sorted(glob.glob(directory + "/*.trace"), key=lambda p: int(os.path.basename(p)[:-6])):
                with open(path, encoding="utf-8", errors="surrogateescape") as f:
                    yield from f

    def report_needed_sources(self):
        """Writes the names of sources that something else than the stand-in uses."""
        needed = set(lines(self.directory + "/state/needed_sources"))
        if os.path.exists(self.directory + "/needed_sources.json"):
            with open(self.directory + "/needed_sources.json", encoding="utf-8") as f:
                needed.update(json.load(f))
        if "*" in needed:
            needed |= self.narrowed
        read = set()
        for line in self.traces():
            match = READ.match(line)
            if match:
                path = os.path.join(self.spec["build-root"], match[1])
                path = "/" + partial_build.follow(self.stage.root, path).lstrip("/")
                read.add(os.path.relpath(path, self.spec["build-root"]))
        read &= self.narrowed - needed
        needed |= read - self.only_installed(read)
        # One that commands change is likely to retain the rest of its code.
        for path in self.narrowed:
            full = "%s/%s" % (self.root, path)
            if path not in needed and os.path.isfile(full):
                with open(full, "rb") as f, open(self.original(path), "rb") as g:
                    if f.read() != g.read():
                        needed.add(path)
        needed &= self.narrowed
        if needed:
            build_element.write(self.output + "/needed_sources.json", json.dumps(sorted(needed)))
        return bool(needed)

    def only_installed(self, paths):
        """Returns those that commands just copy to where these get installed."""
        if not paths:
            return set()
        result = set(paths)
        for name in glob.glob(self.tmp + "/*.processes"):
            with open(name, encoding="utf-8") as f:
                for line in f:
                    process = json.loads(line)
                    files = process.get("files") or ()
                    if os.path.basename(process.get("program") or "") in COPIES and all(
                            access["kind"] not in ("write", "update") for access in files):
                        continue
                    # The stand-in inspects files, instead of reading these.
                    result.difference_update(access["path"] for access in files if access["kind"] == "read")
        # Elements that use this one need these.
        root = "%s/%s" % (self.stage.root, self.stage.directory(self.spec["install-root"]))
        headers = {name for _, _, names in os.walk(root + "/usr/include") for name in names}
        headers |= {name for _, _, names in os.walk(root + "/usr/lib") for name in names if HEADER.fullmatch(name)}
        return {path for path in result if os.path.basename(path) not in headers}

    def check_commands(self):
        for path in glob.glob(self.directory + "/loaded.*"):
            with open(path, encoding="utf-8", errors="replace") as f:
                if self.DIRECTORY + "/state/loaded" in f.read():
                    raise Refused("A command loads a library that the element builds")
        for line in self.traces():
            command = EXECUTE.match(line)
            if not command:
                continue
            program, *arguments = ARGUMENT.findall(command[2]) or [""]
            inspects = INSPECTS.fullmatch(os.path.basename(program))
            # Libtool uses it to tell the linker which symbols to export.
            if not inspects or inspects[1] == "nm" and "-B" in arguments:
                continue
            options = [a for a in arguments if a.startswith("-")]
            if inspects[1] == "objcopy" and options and all(map(HARMLESS.fullmatch, options)):
                continue
            for argument in arguments:
                path = os.path.normpath(os.path.join(command[1] or "/", argument))
                name = os.path.basename(path)
                if path.startswith(self.spec["build-root"] + "/") and not name.startswith("conftest") and (
                        COMPILED.fullmatch(name) or self.is_compiled(path)):
                    raise Refused("%s uses %s" % (inspects[1], os.path.relpath(path, self.spec["build-root"])))

    def is_compiled(self, path):
        full = "%s/%s" % (self.stage.root, partial_build.follow(self.stage.root, path))
        return os.path.isfile(full) and record.is_compiled(full)

    # Conversion

    def convert_recording(self, directory):
        spec, root = self.spec, self.root
        for path, _, names in os.walk(self.recording + "/files"):
            for name in names:
                # Commands may have deleted it since.
                full = os.path.join(root, os.path.relpath(path, self.recording + "/files"), name)
                if not os.path.lexists(full):
                    os.makedirs(os.path.dirname(full), exist_ok=True)
                    shutil.copyfile(os.path.join(path, name), full)
        with open(self.recording + "/changes.json", encoding="utf-8") as f:
            for path in json.load(f)["compiled"]:
                if os.path.isfile("%s/%s" % (root, path)):
                    os.truncate("%s/%s" % (root, path), 0)
        with open(directory + "/trace", "w", encoding="utf-8", errors="surrogateescape") as f:
            f.writelines(self.traces())
            for path in lines(directory + "/state/opened"):
                f.write('openat(AT_FDCWD, "%s", O_RDONLY) = ?\n' % path)
        build_element.write(directory + "/imports.json", json.dumps(self.dependencies.manifest()))
        build_element.write(directory + "/environment.json", json.dumps(self.build_environment()))
        os.mkdir(directory + "/files")
        with open(directory + "/log", "wb") as log:
            status = subprocess.run([
                self.sibling("convert-element-trace"),
                "--trace", directory + "/trace",
                "--built-tree", root,
                "--build-environment", directory + "/environment.json",
                "--imports-manifest", directory + "/imports.json",
                "--bazel-package-path", self.options["package_path"],
                "--out-build", directory + "/files/BUILD.bazel",
                "--out-exports", directory + "/exports.json",
                "--out-report", directory + "/refused.json",
                "--stand-ins", directory + "/state/stand_ins",
                "--original-sources", self.sources + "/tree",
                "--out-needed-sources", directory + "/needed_sources.json",
            ] + [
                "--processes=%s/%d.processes" % (self.tmp, i) for i in range(len(spec["commands"]))
            ] + (["--out-profile", self.output + "/profile.json"] if self.options["profile"] else []), stdin=subprocess.DEVNULL, stdout=log, stderr=log, check=False).returncode
        build_element.write(directory + "/status", str(status))
        if status:
            return
        with open(directory + "/files/BUILD.bazel", encoding="utf-8") as f:
            targets = CONVERTED.findall(f.read())
        with open(directory + "/refused.json", encoding="utf-8") as f:
            refused = json.load(f)
        build_element.write(directory + "/report.json", json.dumps(
            {"targets": ["//:" + name for name in targets], "refused": refused}))

    def build_environment(self):
        """In the format that convert-element-trace expects."""
        with open(self.recording + "/reads.json", encoding="utf-8") as f:
            reads = json.load(f)
        headers, system_libraries = [], set()
        prefix = self.options["package_path"].removesuffix(self.options["repository"])
        for name, files in reads.items():
            repository = self.options["repositories"].get(name)
            if repository:
                used = {read: installed for read, installed in files.items() if introspect.HEADERS.fullmatch("/" + installed)}
                if used:
                    headers.append({
                        "files": used,
                        "label": "@%s//:installed_headers" % repository,
                        "root": "%s%s/conversion/installed" % (prefix, repository),
                    })
        # The trace only has them if a program got linked.
        toolchain = {name for _, names in self.spec["layout"] for name in names} - self.options["repositories"].keys()
        for name in toolchain:
            artifact = self.artifacts[name]
            for path in [*artifact.files(), *artifact.links]:
                library = interfaces.LIBRARY.fullmatch(path)
                if library and library[1] not in ("c", "gcc", "gcc_s"):
                    system_libraries.add(library[1])
        return {
            "headers": headers,
            "installed": self.installed_libraries(),
            "public_headers": ":installed_headers",
            # Actions have a sandbox of their own.
            "rules_root": self.spec["build-root"],
            "source_root": self.spec["build-root"],
            "system_libraries": sorted(system_libraries),
            "toolchain_copts": self.options["toolchain_copts"],
            "without_libc": self.options["without_libc"],
        }

    def installed_libraries(self):
        """Maps the paths of libraries that got installed to what these are links to."""
        root = "%s/%s" % (self.stage.root, self.stage.directory(self.spec["install-root"]))
        result = {}
        for directory, directories, names in os.walk(root):
            for name in names + directories:
                full = os.path.join(directory, name)
                path = os.path.relpath(full, root)
                if not interfaces.LIBRARY.fullmatch(path) or re.search(r"/(debug|gconv)/", path):
                    continue
                resolved = partial_build.follow(root, path)
                if os.path.isfile("%s/%s" % (root, resolved)):
                    result[path] = "" if resolved == path else "/" + resolved
        return result

    def used_headers(self):
        # The targets refer to these already.
        return []

    def original(self, path):
        kept = "%s/%s" % (self.kept, path)
        return kept if self.kept and os.path.exists(kept) else super().original(path)

    def lacks_code(self, path, full):
        return path in self.narrowed

    def words(self, rules):
        # That everything else works with interfaces is known by now.
        text = "\n".join(rules)
        tools = set(self.tools).intersection(introspect.WORD.findall(text))
        return tools.union(*(RUNS.get(tool, ()) for tool in tools))

    def sufficing(self, text):
        result = super().sufficing(text)
        if not PROGRAM_OF_PROJECT.search(text):
            return result
        # These need the libraries that they use.
        used = set(re.findall(r"@(bst_\w+)//:library_", text))
        return [name for name in result if self.options["repositories"].get(name) not in used]

    # Interface

    def recipe(self, path):
        """Returns what the stand-in would do to create a file, if it is a placeholder."""
        with open(path, "rb") as f:
            match = RECIPE.search(f.read())
        if not match:
            return None
        with open("%s/state/recipes/%s" % (self.directory, match[1].decode()), encoding="utf-8") as f:
            return json.load(f)

    def write_interface(self):
        """Writes what got installed, with empty files for compiled code."""
        with open(self.output + "/build_files.json", encoding="utf-8") as f:
            build_files = json.load(f)
        self.stage.resolved = {"": ""}
        output, self.output = self.output, self.output + "/interface"
        self.collect_installed()
        placeholders, inputs = {}, {}
        lacking = set()
        for path in self.narrowed:
            with open("%s/tree/%s" % (self.sources, path), "rb") as f:
                lacking.add(f.read())
        for path in list(build_element.Artifact(self.output).files()):
            full = "%s/files/%s" % (self.output, path)
            if not record.is_compiled(full):
                replace_in_file(full, self.LIBTOOL_LINE, b"")
                if lacks_contents(full, lacking):
                    placeholders[path] = "file"
                    os.truncate(full, 0)
                continue
            recipe = self.recipe(full)
            placeholders[path] = "file" if "/debug/" in path else kind_of(full)
            if recipe and recipe.get("linker"):
                inputs[path] = [os.path.basename(i["path"]) for i in (recipe.get("inputs") or {}).values()]
            os.truncate(full, 0)
        # Libraries by all names that they got installed with.
        artifact = build_element.Artifact(self.output)
        names = {os.path.basename(path): path for path in placeholders}
        for path in artifact.links:
            target = resolve(artifact, path)
            if target in placeholders:
                names.setdefault(os.path.basename(path), target)
        needed = collections.defaultdict(list)
        for path, others in inputs.items():
            for name in others:
                other = names.get(name)
                if other and other != path and other not in needed[path]:
                    needed[path].append(other)
        self.finish_interface(placeholders, {}, needed, build_files)
        self.output = output


def replace_in_file(path, former, replacement):
    """Changes the contents of a file, but not its modification time, which Make looks at."""
    with open(path, "rb") as f:
        data = f.read()
    if former in data:
        status = os.stat(path)
        with open(path, "wb") as f:
            f.write(data.replace(former, replacement))
        os.utime(path, ns=(status.st_atime_ns, status.st_mtime_ns))


def lacks_contents(path, lacking):
    """Whether a file is what the stand-in for a tool wrote, or one of a set of others.

    It may have been compressed since."""
    with open(path, "rb") as f:
        data = f.read()
    if data.startswith(b"\x1f\x8b"):
        try:
            data = gzip.decompress(data)
        except (EOFError, OSError):
            return False
    return GENERATED in data or data in lacking


def resolve(artifact, path):
    """Follows links of an artifact to other files of it."""
    for _ in range(40):
        if path not in artifact.links:
            break
        path = os.path.normpath(os.path.join("/", os.path.dirname(path), artifact.links[path])).lstrip("/")
    return path


def kind_of(path):
    """Returns the kind of a file with compiled code, as introspect.py has these."""
    with open(path, "rb") as f:
        data = f.read(64)
    # Libraries that can be executed as well have a name that tells what they are.
    if data.startswith(b"\x7fELF") and data[16] in (2, 3) and not interfaces.LIBRARY.fullmatch(path):
        with open(path, "rb") as f:
            if has_interpreter(f.read()):
                return "program"
    return "library"


def has_interpreter(data):
    wide = data[4] == 2
    offset = int.from_bytes(data[32:40] if wide else data[28:32], "little")
    position = 54 if wide else 42
    size, count = (int.from_bytes(data[p:p + 2], "little") for p in (position, position + 2))
    return any(data[offset + i * size:offset + i * size + 4] == b"\x03\0\0\0" for i in range(count))


if __name__ == "__main__":
    introspect.main(DryRun)
