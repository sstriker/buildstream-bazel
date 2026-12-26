"""Builds the artifact of a BuildStream element.

    build_element.py [--record=<build-tracer>,<directory>]
        <element.json> <sources> <project> <rootfs> <output> [<name>=<artifact>...]

An artifact is a directory that contains:

    files/         its regular files
    tree.json      its directories and symlinks, which Bonanza would alter
    public.json    what elements that depend on it need to know about it

The sandbox is a directory that has hard links to the files of all
dependencies. They are read-only, which protects the originals.

With --record, the directory gets what record.py describes.
"""

import contextlib
import fnmatch
import json
import lzma
import os
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import zipfile

import namespaces

# Workers don't permit it. If this were to fail, permissions would not be set.
tarfile.TarFile.chown = lambda *_, **__: None

# Modules that only a few elements need are imported where they are used, and are
# only inputs of those elements. Otherwise changing them rebuilds everything.
START = time.monotonic()

# Like BuildStream, give all sources the same modification time. Otherwise make
# may attempt to regenerate files, such as configure scripts. It is the time that
# files on Bonanza's workers have by default, as workers don't store it: those
# that the kernel evicts from its cache get this time again.
SOURCE_TIME = 946684800

# How much of the output to provide. Bonanza fails if it exceeds a megabyte.
MAXIMUM_OUTPUT = 512 * 1024

# Where commands find the jobserver of the worker, and what the versions of tools
# that support it contain. Others fail or ignore it.
JOBSERVER = "/.jobserver"
JOBSERVER_TOOLS = {"make": b"fifo:%s", "ninja": b"jobserver-auth="}


def log(message):
    print("[%7.1f] %s" % (time.monotonic() - START, message), file=sys.stderr, flush=True)


@contextlib.contextmanager
def limited_output():
    """Only writes the last part of what this and other processes output."""
    sys.stderr.flush()
    original = os.dup(2)
    with tempfile.TemporaryFile() as output:
        os.dup2(output.fileno(), 2)
        try:
            yield
        finally:
            sys.stderr.flush()
            os.dup2(original, 2)
            os.close(original)
            size = output.seek(0, os.SEEK_END)
            output.seek(max(0, size - MAXIMUM_OUTPUT))
            if size > MAXIMUM_OUTPUT:
                log("Omitted the first %d bytes of the output" % output.tell())
            sys.stderr.buffer.write(output.read())
            sys.stderr.flush()


def open_tar(path):
    with open(path, "rb") as f:
        if f.read(4) != b"LZIP":
            return tarfile.open(path)
        # Python knows LZMA, but not this container for it.
        f.seek(0)
        data = f.read()
    output = tempfile.TemporaryFile()
    while data[:4] == b"LZIP":
        size = 1 << (data[5] & 31)
        decompressor = lzma.LZMADecompressor(lzma.FORMAT_RAW, filters=[{
            "id": lzma.FILTER_LZMA1, "dict_size": size - (size >> 4) * (data[5] >> 5), "lc": 3, "lp": 0, "pb": 2}])
        output.write(decompressor.decompress(data[6:]))
        # The checksum and sizes follow each member.
        data = decompressor.unused_data[20:]
    output.seek(0)
    return tarfile.open(fileobj=output)


class Tree:
    """A root directory in which paths resolve like they do after chroot()."""

    def __init__(self, root):
        self.root = root
        self.resolved = {"": ""}
        os.makedirs(root, exist_ok=True)

    def directory(self, path):
        """Creates a directory, and returns its path without symlinks."""
        path = path.strip("/")
        if path in self.resolved:
            return self.resolved[path]
        parent, _, name = path.rpartition("/")
        result = (self.directory(parent) + "/" + name).strip("/")
        full = "%s/%s" % (self.root, result)
        for _ in range(40):
            if not os.path.islink(full):
                break
            target = os.readlink(full)
            result = os.path.normpath("/" + (
                target if target.startswith("/") else "%s/../%s" % (result, target))).strip("/")
            result = self.directory(result)
            full = "%s/%s" % (self.root, result)
        else:
            sys.exit("Too many levels of symbolic links: " + path)
        if not os.path.isdir(full):
            if os.path.lexists(full):
                os.unlink(full)
            os.mkdir(full)
        self.resolved[path] = result
        return result

    def locate(self, path):
        parent, _, name = path.strip("/").rpartition("/")
        return "%s/%s/%s" % (self.root, self.directory(parent), name)

    def replace(self, path):
        """Where to create a file or symlink, or None to keep the directory there."""
        full = self.locate(path)
        if os.path.islink(full) or os.path.isfile(full):
            os.unlink(full)
            self.resolved = {"": ""}
        elif os.path.isdir(full):
            if os.listdir(full):
                return None
            os.rmdir(full)
            self.resolved = {"": ""}
        return full


class Artifact:
    def __init__(self, path):
        self.path = path
        with open(path + "/tree.json", encoding="utf-8") as f:
            tree = json.load(f)
        self.directories, self.links = tree["directories"], tree["links"]
        with open(path + "/public.json", encoding="utf-8") as f:
            self.public = json.load(f)

    def files(self):
        root = self.path + "/files"
        for directory, _, names in os.walk(root):
            relative = directory[len(root) + 1:]
            for name in names:
                yield "%s/%s" % (relative, name) if relative else name

    def stage(self, tree, location="/", selected=lambda path: True):
        prefix = location.strip("/")
        prefix = prefix + "/" if prefix else ""
        for path in self.directories:
            if selected(path):
                tree.directory(prefix + path)
        for path in self.files():
            if selected(path):
                full = tree.replace(prefix + path)
                if full:
                    os.link("%s/files/%s" % (self.path, path), full)
        for path, target in self.links.items():
            if selected(path):
                full = tree.replace(prefix + path)
                if full:
                    os.symlink(target, full)

    def filter(self, include, exclude, orphans):
        """Which paths belong to the given split domains."""
        rules = {
            domain: re.compile("|".join(map(glob_to_regex, globs)) or r"(?!)")
            for domain, globs in self.public["split-rules"].items()
        }
        # BuildStream considers all domains if none are listed.
        include = include or list(rules)

        def selected(path):
            domains = {d for d, rule in rules.items() if rule.fullmatch("/" + path)}
            if domains.intersection(exclude):
                return False
            return bool(domains.intersection(include)) or (orphans and not domains)
        return selected


def glob_to_regex(glob):
    """Equivalent to buildstream.utils._glob2re()."""
    result = ""
    for token in re.findall(r"\*\*/?|\*|\?|\[[^]]+\]|.", glob, re.S):
        if token.startswith("**"):
            result += ".*" + re.escape(token[2:])
        elif token == "*":
            result += "[^/]*"
        elif token == "?":
            result += "[^/]"
        elif len(token) > 1:
            result += token.replace("[!", "[^", 1)
        else:
            result += re.escape(token)
    return "(?:%s)" % result


def check(command, status):
    if status:
        sys.exit("Command failed with exit code %d:\n%s" % (status, command[-1][:2000]))


class Build:
    def __init__(self, spec, sources, project, rootfs, output, artifacts, recording=None):
        self.spec = spec
        self.sources = sources
        self.project = project
        self.rootfs = rootfs
        self.output = output
        self.artifacts = artifacts
        self.recording = recording
        self.tmp = tempfile.mkdtemp(prefix="bst-")
        self.stage = Tree(os.path.abspath("stage"))
        self.binds = {"/proc": "/proc", "/dev": "/dev", self.tmp: "/tmp"}

    # Commands

    def proot(self, root, directory, command, environment, binds=()):
        """Runs a command, and exits if it fails."""
        arguments = [self.rootfs + "/proot", "-0", "-r", root, "-b", "/proc", "-b", "/dev",
                     "-b", self.tmp + ":/tmp"]
        for path in binds:
            arguments += ["-b", path]
        check(command, subprocess.run(
            arguments + ["-w", directory] + command, env={"PROOT_TMP_DIR": self.tmp} | environment,
            stdin=subprocess.DEVNULL, stdout=sys.stderr).returncode)

    def tool(self, directory, *command):
        """Runs one of our own tools on the sources."""
        self.proot(
            self.rootfs + "/root", directory, list(command),
            {"PATH": "/usr/bin", "HOME": "/tmp", "LC_ALL": "C.UTF-8"},
            [os.path.abspath(p) for p in (".", self.project, self.sources)])

    def run(self, command, environment, directory, wrapper=()):
        log("+ " + command.strip().partition("\n")[0][:200])
        arguments = [*wrapper, "/bin/sh", "-e", "-c", command + "\n"]
        if namespaces.available():
            check(arguments, namespaces.run(
                self.stage.root, self.binds, directory, arguments, environment))
        else:
            self.proot(self.stage.root, directory, arguments, environment)

    def use_jobserver(self):
        """Has commands share the processors of the worker with those of other elements.

        Elements specify a fixed number of jobs. That is used if the worker does
        not have a jobserver, or if the element has tools that don't support it.
        """
        jobserver = re.fullmatch(r"(-j(\d+) --jobserver-auth=fifo:)(/.+)/([^/]+)", os.environ.get("MAKEFLAGS", ""))
        environment = self.spec["environment"]
        jobs = environment.get("MAKEFLAGS", environment.get("JOBS", "1")).removeprefix("-j")
        if not jobserver or not namespaces.available() or jobs == "1":
            return
        for tool, content in JOBSERVER_TOOLS.items():
            path = self.stage.locate("/usr/bin/" + tool)
            if os.path.exists(path):
                with open(path, "rb") as f:
                    if content not in f.read():
                        return
        options, slots, directory, name = jobserver.groups()
        self.binds[directory] = JOBSERVER
        environment["MAKEFLAGS"] = "%s%s/%s" % (options, JOBSERVER, name)
        environment["CARGO_BUILD_JOBS"] = slots
        # Tools ignore the jobserver if the number of jobs is given.
        if environment.get("JOBS", "").startswith("-j"):
            environment["JOBS"] = ""
        self.spec["commands"] = [
            re.sub(r"^(.*\bninja\b.*) -j \$\{JOBS\}", r"\1", command, flags=re.MULTILINE)
            for command in self.spec["commands"]
        ]
        log("Using the jobserver of the worker, which has %s slots" % slots)

    # Dependencies

    def stage_dependencies(self):
        for location, names in self.spec["layout"]:
            for name in names:
                self.artifacts[name].stage(self.stage, location)
        log("Staged dependencies")

    def integrate(self):
        for location, names in self.spec["layout"]:
            if location == "/":
                for name in names:
                    public = self.artifacts[name].public
                    for command in public["integration-commands"]:
                        self.run(command, public["environment"], "/")
        # They may have replaced directories.
        self.stage.resolved = {"": ""}

    # Sources

    def stage_sources(self, directory):
        root = self.stage.root + "/" + self.stage.directory(directory)
        for i, source in enumerate(self.spec["sources"]):
            destination = os.path.join(root, source.get("directory", ""))
            os.makedirs(destination, exist_ok=True)
            getattr(self, "stage_" + source["kind"])(source, "%s/%d" % (self.sources, i), destination)
        for path, directories, files in os.walk(root):
            for name in directories + files:
                full = os.path.join(path, name)
                if not os.path.islink(full):
                    # BuildStream only stores whether files are executable.
                    mode = os.stat(full).st_mode
                    os.chmod(full, 0o755 if mode & 0o100 or os.path.isdir(full) else 0o644)
                    os.utime(full, (SOURCE_TIME, SOURCE_TIME))
        log("Staged sources")

    def unpack(self, archive, destination, base_dir, exclude=()):
        """Extracts a tar file, without the directory that everything is in.

        If there is no such directory, base_dir must be None."""
        with open_tar(archive) as tar:
            members = tar.getmembers()
            prefix = ""
            if base_dir is None:
                names = [m.name.removeprefix("./") for m in members]
                top = {name.partition("/")[0] for name in names if "/" in name}
                files = [n for n in names if "/" not in n and n not in top | {"", "."}]
                base_dir = "" if files and len(top) != 1 else "*"
            if base_dir:
                names = sorted({
                    "/".join(m.name.removeprefix("./").split("/")[:base_dir.count("/") + 1])
                    for m in members if m.name not in (".", "./")})
                prefix = next((n for n in names if fnmatch.fnmatchcase(n, base_dir)), None)
                if prefix is None:
                    sys.exit("%s has no directory %s" % (archive, base_dir))
                prefix += "/"
            selected = []
            for member in members:
                name = member.name.removeprefix("./")
                if not name.startswith(prefix) or name in ("", "."):
                    continue
                name = name[len(prefix):]
                if any(re.fullmatch(glob_to_regex(e), name) for e in exclude):
                    continue
                link = member.linkname
                if member.islnk():
                    link = link.removeprefix("./").removeprefix(prefix)
                selected.append(member.replace(name=name, linkname=link, deep=False))
            tar.extractall(destination, selected, filter="tar")

    def stage_tar(self, source, path, destination):
        self.unpack(path + "/file", destination, source["base_dir"])

    def stage_anitya(self, source, path, destination):
        self.unpack(path + "/file", destination, None, source.get("exclude", ()))

    def stage_cpan(self, source, path, destination):
        if source["urls"][0].endswith(".zip"):
            self.stage_zip({"base_dir": "*"}, path, destination)
        else:
            self.unpack(path + "/file", destination, "*")

    stage_pypi = stage_cpan

    def stage_cargo2(self, source, path, destination):
        import cargo_vendor
        cargo_vendor.vendor(source, path, destination, self.checkout)

    def stage_go_mod_vendor(self, source, path, destination):
        import go_vendor
        go_vendor.vendor(source, path, destination, self.unzip)

    def stage_zip(self, source, path, destination):
        prefix = ""
        if source["base_dir"]:
            with zipfile.ZipFile(path + "/file") as archive:
                top = {n.split("/")[0] for n in archive.namelist()}
            prefix = next((n for n in sorted(top) if fnmatch.fnmatchcase(n, source["base_dir"])), None)
            if prefix is None:
                sys.exit("The archive has no directory " + source["base_dir"])
            prefix += "/"
        self.unzip(path + "/file", destination, prefix, True)

    def unzip(self, path, destination, prefix, attributes=False):
        os.makedirs(destination, exist_ok=True)
        with zipfile.ZipFile(path) as archive:
            for member in archive.infolist():
                if member.filename.startswith(prefix) and member.filename != prefix:
                    member.filename = member.filename[len(prefix):]
                    output = archive.extract(member, destination)
                    mode = member.external_attr >> 16 if member.create_system == 3 else 0
                    if attributes and stat.S_ISLNK(mode):
                        os.unlink(output)
                        os.symlink(archive.read(member).decode(), output)
                    elif attributes and mode & 0o500 == 0o500 and os.path.isfile(output):
                        os.chmod(output, 0o755)

    def stage_remote(self, source, path, destination):
        output = os.path.join(destination, source["filename"])
        shutil.copyfile(path + "/file", output)
        os.chmod(output, 0o755 if source["executable"] else 0o644)

    def stage_docker(self, _, path, destination):
        with open(path + "/manifest.json", encoding="utf-8") as f:
            layers = len(json.load(f)["layers"])
        if layers != 1:
            sys.exit("Images with multiple layers are not supported")
        # Files get their permissions from the archive, and devices don't matter.
        with tarfile.open(path + "/0") as tar:
            for member in tar:
                if member.isfile() or member.isdir() or member.islnk() or member.issym():
                    member.mode |= 0o700 if member.isdir() else 0o600
                    tar.extract(member, destination, filter="tar")

    def checkout(self, source, path, destination):
        self.stage_git_repo(source, path, destination)
        shutil.rmtree(destination + "/.git")

    def stage_git_repo(self, source, path, destination):
        git = destination + "/.git"
        shutil.copytree(path + "/git", git)
        for directory, _, names in os.walk(git):
            os.chmod(directory, 0o755)
            for name in names:
                os.chmod(os.path.join(directory, name), 0o644)
        # Bonanza does not preserve empty directories.
        for name in ("refs/heads", "refs/tags", "objects/info", "objects/pack"):
            os.makedirs("%s/%s" % (git, name), exist_ok=True)
        self.tool(destination, "git", "config", "core.bare", "false")
        self.tool(destination, "git", "reset", "--quiet", "--hard", source["commit"])

    def stage_git_module(self, source, path, destination):
        destination = os.path.join(destination, source["path"])
        os.makedirs(destination, exist_ok=True)
        self.stage_git_repo(source, path, destination)

    def stage_local(self, source, _, destination):
        path = "%s/%s" % (self.project, source["path"])
        if os.path.isdir(path):
            shutil.copytree(path, destination, symlinks=True, dirs_exist_ok=True)
        else:
            shutil.copy(path, destination)

    def stage_patch(self, source, _, destination):
        path = "%s/%s" % (self.project, source["path"])
        self.apply(destination, sorted(
            "%s/%s" % (path, n) for n in os.listdir(path)) if os.path.isdir(path) else [path], source["strip"])

    def stage_patch_queue(self, source, _, destination):
        path = "%s/%s" % (self.project, source["path"])
        for name in sorted(os.listdir(path)):
            self.tool(destination, "git", "apply", os.path.abspath("%s/%s" % (path, name)))

    def apply(self, destination, patches, strip):
        for patch in patches:
            self.tool(destination, "patch", "-p%d" % strip, "--batch", "-i", os.path.abspath(patch))

    # Results

    def collect(self, root):
        """Moves a directory to the output."""
        files = self.output + "/files"
        os.rename(root, files)
        directories, links = [], {}
        for directory, names, other in os.walk(files):
            relative = directory[len(files) + 1:]
            if relative:
                directories.append(relative)
            for name in names + other:
                full = "%s/%s" % (directory, name)
                path = "%s/%s" % (relative, name) if relative else name
                if os.path.islink(full):
                    links[path] = os.readlink(full)
                    os.unlink(full)
        with open(self.output + "/tree.json", "w", encoding="utf-8") as f:
            json.dump({"directories": sorted(directories), "links": links}, f, indent=0, sort_keys=True)

    def execute(self):
        spec, kind = self.spec, self.spec.get("type")
        if spec.get("unsupported"):
            sys.exit("Not supported: %s" % spec["unsupported"])
        public = spec["public"]
        result = os.path.abspath("result")
        if kind in ("build", "script"):
            self.stage_dependencies()
            self.integrate()
            # /tmp is a mount point.
            for path in ("/proc", "/dev", "/tmp", spec["directory"], spec["install-root"]):
                self.stage.directory(path)
            if kind == "build":
                self.stage_sources(spec["build-root"])
                self.stage.directory(spec["directory"])
            spec["environment"] = dict(public["environment"])
            if kind == "build":
                self.use_jobserver()
            if self.recording:
                import record
                record.run_commands(self, *self.recording)
            else:
                for command in spec["commands"]:
                    self.run(command, spec["environment"], spec["directory"])
            self.stage.resolved = {"": ""}
            result = "%s/%s" % (self.stage.root, self.stage.directory(spec["install-root"]))
        elif kind == "import":
            self.stage_sources("input")
            tree = Tree(result)
            target = "%s/%s" % (result, tree.directory(spec["target"]))
            shutil.rmtree(target)
            os.rename("%s/input/%s" % (self.stage.root, spec["source"].strip("/")), target)
        elif kind == "stack":
            os.mkdir(result)
        elif kind == "filter":
            name = spec["layout"][0][1][0]
            artifact = self.artifacts[name]
            artifact.stage(Tree(result), selected=artifact.filter(
                spec["include"], spec["exclude"], spec["include-orphans"]))
            if spec["pass-integration"]:
                public["integration-commands"] = \
                    artifact.public["integration-commands"] + public["integration-commands"]
        elif kind == "files":
            for path, content in spec["files"].items():
                write(Tree(result).locate(path), content)
            os.makedirs(result, exist_ok=True)
        elif kind in ("collect_integration", "compose", "flatpak_image"):
            import images
            result = getattr(images, kind)(self, result)
        self.collect(result)
        with open(self.output + "/public.json", "w", encoding="utf-8") as f:
            json.dump(public, f, indent=0, sort_keys=True)
        shutil.rmtree(self.tmp, ignore_errors=True)
        log("Done")


def write(path, content):
    with open(path, "w", encoding="utf-8") as f:
        f.write(content)


def main():
    arguments, recording = sys.argv[1:], None
    if arguments[0].startswith("--record="):
        recording = [os.path.abspath(p) for p in arguments.pop(0).removeprefix("--record=").split(",")]
    element, sources, project, rootfs, output, *artifacts = arguments
    with open(element, encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    for directory in [output] + (recording[1:] if recording else []):
        os.makedirs(directory, exist_ok=True)
    with limited_output():
        Build(
            spec, os.path.abspath(sources), os.path.abspath(project), os.path.abspath(rootfs), os.path.abspath(output),
            {name: Artifact(os.path.abspath(path)) for name, path in (a.split("=", 1) for a in artifacts)},
            recording,
        ).execute()


if __name__ == "__main__":
    main()
