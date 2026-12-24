"""Builds the artifact of a BuildStream element.

    build_element.py <element.json> <sources> <project> <rootfs> <output> [<name>=<artifact>...]

An artifact is a directory that contains:

    files/         its regular files
    tree.json      its directories and symlinks, which Bonanza would alter
    public.json    what elements that depend on it need to know about it

The sandbox is a directory that has hard links to the files of all
dependencies. They are read-only, which protects the originals.
"""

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

import cargo_vendor
import namespaces

START = time.monotonic()

# Like BuildStream, give all sources the same modification time. Otherwise make
# may attempt to regenerate files, such as configure scripts. It is the time that
# files on Bonanza's workers have by default, as workers don't store it: those
# that the kernel evicts from its cache get this time again.
SOURCE_TIME = 946684800


def log(message):
    print("[%7.1f] %s" % (time.monotonic() - START, message), file=sys.stderr, flush=True)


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
    def __init__(self, spec, sources, project, rootfs, output, artifacts):
        self.spec = spec
        self.sources = sources
        self.project = project
        self.rootfs = rootfs
        self.output = output
        self.artifacts = artifacts
        self.tmp = tempfile.mkdtemp(prefix="bst-")
        self.stage = Tree(os.path.abspath("stage"))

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

    def run(self, command, environment, directory):
        log("+ " + command.strip().partition("\n")[0][:200])
        arguments = ["/bin/sh", "-e", "-c", command + "\n"]
        if namespaces.available():
            check(arguments, namespaces.run(
                self.stage.root, {"/proc": "/proc", "/dev": "/dev", self.tmp: "/tmp"},
                directory, arguments, environment))
        else:
            self.proot(self.stage.root, directory, arguments, environment)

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
        """Extracts a tar file, without the directory that everything is in."""
        with open_tar(archive) as tar:
            members = tar.getmembers()
            prefix = ""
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
        self.unpack(path + "/file", destination, "*", source.get("exclude", ()))

    def stage_cpan(self, source, path, destination):
        if source["urls"][0].endswith(".zip"):
            self.stage_zip({"base_dir": "*"}, path, destination)
        else:
            self.unpack(path + "/file", destination, "*")

    stage_pypi = stage_cpan

    def stage_cargo2(self, source, path, destination):
        cargo_vendor.vendor(source, path, destination, self.checkout)

    def stage_go_mod_vendor(self, source, path, destination):
        """Mimics "go mod vendor"."""
        with open(destination + "/go.mod", encoding="utf-8") as f:
            lines = [line.split() for line in f]
        explicit = {p[0] for p in lines if len(p) > 1 and p[1].startswith("v")}
        # replace <module> <version> => <module> <version>
        replaced = {(p[4], p[5]): (p[1], p[2]) for p in lines if len(p) == 6 and p[0] == "replace"}
        if any(len(p) > 3 and p[0] == "replace" and len(p) != 6 for p in lines):
            sys.exit("Unsupported replace directive in go.mod")
        vendor = destination + "/vendor"
        os.makedirs(vendor, exist_ok=True)
        output = []
        for i, module in enumerate(source["files"]):
            name, version = module["module"], module["version"]
            original, original_version = replaced.get((name, version), (name, version))
            directory = "%s/%s" % (vendor, original)
            self.unzip("%s/%d/file" % (path, i), directory, "%s@%s/" % (name, version))
            if original in explicit:
                output.append("# %s %s" % (original, original_version) + (
                    " => %s %s" % (name, version) if original != name or original_version != version else ""))
                go = ""
                if os.path.exists(directory + "/go.mod"):
                    with open(directory + "/go.mod", encoding="utf-8") as f:
                        go = next(("; " + line.rstrip("\n") for line in f if line.startswith("go ")), "")
                output.append("## explicit" + go)
            else:
                output.append("# " + name)
            for root, directories, files in os.walk(directory):
                directories.sort()
                if "go.mod" in files or any(f.endswith(".go") for f in files):
                    output.append(os.path.relpath(root, vendor))
        with open(vendor + "/modules.txt", "a", encoding="utf-8") as f:
            f.writelines(line + "\n" for line in output)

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
            for command in spec["commands"]:
                self.run(command, public["environment"], spec["directory"])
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
        elif kind == "compose":
            result = self.compose(result)
        elif kind == "flatpak_image":
            result = self.flatpak_image()
        elif kind == "files":
            for path, content in spec["files"].items():
                write(Tree(result).locate(path), content)
            os.makedirs(result, exist_ok=True)
        elif kind == "collect_integration":
            path = Tree(result).locate(spec["path"])
            write(path, "#!/bin/sh\nset -e\n\n" + "".join(
                "# integration commands from %s\n" % name + "".join(c + "\n\n" for c in commands)
                for _, names in spec["layout"] for name in names
                if (commands := self.artifacts[name].public["integration-commands"])))
            os.chmod(path, 0o755)
        self.collect(result)
        with open(self.output + "/public.json", "w", encoding="utf-8") as f:
            json.dump(public, f, indent=0, sort_keys=True)
        shutil.rmtree(self.tmp, ignore_errors=True)
        log("Done")

    def flatpak_image(self):
        spec, everything, install = self.spec, "/buildstream/allfiles", "/buildstream/install"
        for location, names in spec["layout"]:
            for name in names:
                artifact = self.artifacts[name]
                if location == everything and (spec["include"] or spec["exclude"]):
                    artifact.stage(self.stage, location, artifact.filter(spec["include"], spec["exclude"], True))
                else:
                    artifact.stage(self.stage, location)
        for path in ("/proc", "/dev", "/tmp", everything, install + "/files"):
            self.stage.directory(path)
        for component in spec["component-ids"]:
            self.run(" ".join([
                "appstreamcli", "compose", "--components", component, "--result-root", install,
                "--prefix", spec["directory"], "--data-dir", everything + spec["directory"] + "/share",
                "--origin", component, everything,
            ]), spec["public"]["environment"], "/")
        self.stage.resolved = {"": ""}
        root = "%s/%s" % (self.stage.root, self.stage.directory(install))
        source = "%s/%s" % (self.stage.root, self.stage.directory(everything))
        if spec["component-type"] == "application":
            os.makedirs(root + "/export", exist_ok=True)
        for section, values in spec["metadata"].items():
            if section.startswith("Extension "):
                os.makedirs("%s/files/%s" % (root, values["directory"]), exist_ok=True)
        merge(source + "/" + spec["directory"].strip("/"), root + "/files")
        if spec["component-type"] == "runtime":
            merge(source + "/etc", root + "/files/etc")
        write(root + "/metadata", "".join(
            "[%s]\n%s\n" % (section, "".join("%s = %s\n" % item for item in values.items()))
            for section, values in spec["metadata"].items()))
        return root

    def compose(self, result):
        spec = self.spec
        names = [n for _, dependencies in spec["layout"] for n in dependencies]
        selection = bool(spec["include"] or spec["exclude"] or not spec["include-orphans"])
        if spec["integrate"]:
            self.stage_dependencies()
            if not selection:
                self.integrate()
                return self.stage.root
            before = listing(self.stage.root)
            self.integrate()
            after = listing(self.stage.root)
        else:
            before = after = set()
        # What dependencies install, plus what integration commands add.
        tree = Tree(result)
        for name in names:
            artifact = self.artifacts[name]
            selected = artifact.filter(spec["include"], spec["exclude"], spec["include-orphans"])
            artifact.stage(tree, selected=lambda p, s=selected: s(p) and not (p in before and p not in after))
        for path in sorted(after):
            source = "%s/%s" % (self.stage.root, path)
            existing = os.path.lexists("%s/%s" % (result, path))
            if path in before and not existing:
                continue
            if os.path.isdir(source) and not os.path.islink(source):
                tree.directory(path)
            elif not existing or not os.path.samestat(os.lstat(source), os.lstat("%s/%s" % (result, path))):
                full = tree.replace(path)
                if full:
                    os.rename(source, full)
        return result


def write(path, content):
    with open(path, "w", encoding="utf-8") as f:
        f.write(content)


def merge(source, destination):
    """Moves the contents of a directory into another."""
    if os.path.isdir(source):
        os.makedirs(destination, exist_ok=True)
        for name in os.listdir(source):
            target = "%s/%s" % (destination, name)
            full = "%s/%s" % (source, name)
            if os.path.isdir(full) and not os.path.islink(full) and os.path.isdir(target):
                merge(full, target)
            else:
                if os.path.lexists(target):
                    os.unlink(target)
                os.rename(full, target)


def listing(root):
    return {
        os.path.relpath(os.path.join(directory, name), root)
        for directory, names, files in os.walk(root) for name in names + files
    }


def main():
    element, sources, project, rootfs, output, *artifacts = sys.argv[1:]
    with open(element, encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    Build(
        spec, os.path.abspath(sources), os.path.abspath(project), os.path.abspath(rootfs), os.path.abspath(output),
        {name: Artifact(os.path.abspath(path)) for name, path in (a.split("=", 1) for a in artifacts)},
    ).execute()


if __name__ == "__main__":
    main()
