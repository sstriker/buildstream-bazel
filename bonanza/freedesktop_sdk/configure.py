"""Configures an element, for dry_run.py to continue with the result.

    configure.py <build-tracer> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]

This is apart from dry_run.py, as configuring takes most of the time, while its result
hardly ever changes. The sources are those that narrow.py stages for this: most only
consist of a marker with their own path.

Commands may copy these, in which case dry_run.py replaces the copy. If they do anything
else with one, the output just has needed_sources.json. The option "kept" is a directory
with those that turned out to be needed earlier, and the output always has kept.json with
their names. If the interface of a dependency doesn't suffice, it has needed.json.

Headers in these interfaces also consist of a marker, unless the option "headers" is a
directory with their contents. See headers.py. If commands use others, or copy one, the
output has needed_headers.json with the names that follow the markers.

Nothing takes the place of the compiler, as checks need an actual one. So this refuses
elements of which these commands also build something that remains. The same goes for
those that change files elsewhere than below the root of the sources. The output then
has failure.json, and dry_run.py runs all of the commands.

Otherwise it has:

    tree/           regular files that got created or changed
    changes.json    other changes, relative to the root of the sources: copies of
                    files with a marker and what these are a copy of, symlinks and
                    their targets, directories, and what got deleted
"""

import json
import os
import re
import shutil
import stat

import build_element
import interfaces
import introspect
import namespaces
import narrow
import record

# These differ each time, or aren't of use anymore.
UNUSED = re.compile(r"(?:.*/)?(?:a\.out|autom4te\.cache|config\.log|conftest(?:\.\w+)*|confdefs\.h)(?:/.*)?")
MARKED = re.compile(re.escape(narrow.MARKER.encode()) + rb"(.+)\n")


class Refused(Exception):
    pass


def read(path):
    with open(path, "rb") as f:
        return f.read()


class Configuration(introspect.Introspection):
    @property
    def root(self):
        """Where the sources are."""
        return "%s/%s" % (self.stage.root, self.stage.directory(self.spec["build-root"]))

    def stage_dependencies(self):
        super().stage_dependencies()
        if not self.options["headers"]:
            return
        with open(self.options["headers"] + "/index.json", encoding="utf-8") as f:
            headers = json.load(f)
        for name, file in headers.items():
            _, element, path = name.split("//", 2)
            for location in [location for location, names in self.spec["layout"] if element in names]:
                full = self.stage.locate("%s/%s" % (location.rstrip("/"), path))
                # Another element may have replaced it, or this has the actual artifact.
                if os.path.isfile(full) and read(full) == os.fsencode(narrow.MARKER + name + "\n"):
                    os.unlink(full)
                    shutil.copyfile("%s/%s" % (self.options["headers"], file), full)

    def run(self, command, environment, directory, wrapper=()):
        """Records which files with a marker the command uses."""
        super().run(command, environment, directory, [*self.track_marked(), *wrapper])

    def add_kept_sources(self, root):
        kept = self.options["kept"]
        paths = [
            os.path.relpath(os.path.join(directory, name), kept)
            for directory, _, names in os.walk(kept) if kept for name in names]
        for path in paths:
            shutil.copyfile("%s/%s" % (kept, path), "%s/%s" % (root, path))
        build_element.write(self.output + "/kept.json", json.dumps(sorted(paths)))

    def execute(self):
        if not namespaces.available():
            # With proot, build-tracer can't tell which files get opened.
            self.refuse("the worker doesn't support user namespaces")
            return
        directory, error = self.directory, None
        # Integration commands of other elements could use some as well.
        shutil.copy(self.converter, directory + "/build-tracer")
        self.needed = set()
        try:
            self.stage_for_commands()
        except SystemExit:
            # Integration commands can use placeholders as well.
            if not self.report_needed(directory):
                raise
            return
        self.before = self.snapshot()
        build_element.write(directory + "/started", "")
        try:
            self.run_commands()
        except SystemExit as e:
            error = Refused("a command failed: %s" % e)
        self.collect_messages()
        self.stage.resolved = {"": ""}
        try:
            changes = self.changes()
            # Either is why commands may fail, but don't need to.
            needs_sources = self.report_needed_contents()
            if self.report_needed(directory) or needs_sources:
                return
            if error:
                raise error
            self.check_elsewhere()
            self.write(changes)
        except Refused as refusal:
            self.refuse(str(refusal))

    def refuse(self, message):
        build_element.write(self.output + "/failure.json", json.dumps(
            {"tier": 1, "code": "not-configured-separately", "message": message[:1000]}))

    def run_commands(self):
        spec = self.spec
        os.mkdir(self.directory + "/ld")
        self.wrap_linkers(self.directory)
        environment = spec["public"]["environment"] | {"COMPILER_PATH": introspect.DIRECTORY + "/ld"}
        for command in spec["commands"][:spec["configure"]]:
            self.run(command, environment, spec["directory"])

    def finished(self):
        # A command that fails always matters.
        return False

    def report_needed_contents(self):
        """Writes the names of files that commands did more with than copying these."""
        # Files can have more on the same line, if a command wrote these.
        self.needed = {
            integration[0] if (integration := interfaces.INTEGRATED.match(name)) else name
            for name in self.needed | self.marked()}
        headers = {name for name in self.needed if name.startswith("//")}
        # What report_needed() tells about.
        integration = {name for name in self.needed if name.startswith(interfaces.INTEGRATION)}
        for kind, names in (("headers", headers), ("sources", self.needed - headers - integration)):
            if names:
                build_element.write("%s/needed_%s.json" % (self.output, kind), json.dumps(sorted(names)))
        return bool(self.needed)

    def used(self):
        return super().used() | {name for name in self.needed if name.startswith(interfaces.INTEGRATION)}

    def snapshot(self):
        """Like that of record.py, and tells which files are executable."""
        return {
            path: (kind, content, kind == "file" and os.access("%s/%s" % (self.root, path), os.X_OK))
            for path, (kind, content) in record.snapshot(self.root).items()}

    def changes(self):
        """Returns what commands changed."""
        root, after = self.root, self.snapshot()
        result = {"copies": {}, "deleted": [], "directories": [], "files": [], "links": {}}
        result["deleted"] = sorted(path for path in self.before if path not in after)
        for path, (kind, content, executable) in sorted(after.items()):
            if self.before.get(path) == after[path] or UNUSED.fullmatch(path):
                continue
            if kind == "link":
                result["links"][path] = content
                continue
            data = read("%s/%s" % (root, path))
            copy = MARKED.fullmatch(data)
            # The result can't refer to files of other elements.
            if copy and not executable and not copy[1].startswith((b"//", interfaces.INTEGRATION.encode())):
                result["copies"][path] = os.fsdecode(copy[1])
            else:
                # Commands don't need to read one to append to it, or to make it executable.
                self.needed.update(map(os.fsdecode, MARKED.findall(data)))
                result["files"].append(path)
        for directory, directories, _ in os.walk(root):
            directories[:] = [d for d in directories if d != ".git"]
            path = os.path.relpath(directory, root)
            if path != "." and not UNUSED.fullmatch(path) and not os.path.isdir("%s/tree/%s" % (self.sources, path)):
                result["directories"].append(path)
        return result

    def check_elsewhere(self):
        """Refuses if commands changed files that are not sources."""
        started = os.stat(self.directory + "/started").st_mtime_ns
        skip = {self.stage.root + "/" + self.stage.directory(path) for path in ("/dev", "/proc", "/tmp", self.spec["build-root"])}
        for directory, directories, names in os.walk(self.stage.root):
            # Python stores what it compiled.
            is_cached = "__pycache__" in directories
            directories[:] = [d for d in directories if d != "__pycache__" and os.path.join(directory, d) not in skip]
            for path in [os.path.join(directory, name) for name in names] + ([] if is_cached else [directory]):
                status = os.lstat(path)
                changed = status.st_mtime_ns
                # Other builds may add links to a file at the same time.
                if status.st_nlink == 1 and not stat.S_ISDIR(status.st_mode):
                    changed = max(changed, status.st_ctime_ns)
                if changed > started:
                    raise Refused("commands change /%s" % os.path.relpath(path, self.stage.root))

    def write(self, changes):
        files = changes.pop("files")
        for path in files:
            if record.is_compiled("%s/%s" % (self.root, path)):
                raise Refused("commands build %s" % path)
        for path in files:
            full, copy = "%s/%s" % (self.root, path), "%s/tree/%s" % (self.output, path)
            os.makedirs(os.path.dirname(copy), exist_ok=True)
            shutil.copyfile(full, copy)
            os.chmod(copy, 0o755 if os.stat(full).st_mode & 0o100 else 0o644)
        build_element.write(self.output + "/changes.json", json.dumps(changes, indent=0, sort_keys=True))


def apply(result, root):
    """Adds what the above wrote to the sources.

    Returns the names of those that got copied, and of files that are complete."""
    written = set()
    with open(result + "/changes.json", encoding="utf-8") as f:
        changes = json.load(f)
    for path in changes["directories"]:
        os.makedirs("%s/%s" % (root, path), exist_ok=True)
    # Do this first, as commands may have moved the original.
    for path, source in changes["copies"].items():
        os.makedirs(os.path.dirname("%s/%s" % (root, path)), exist_ok=True)
        shutil.copy("%s/%s" % (root, source), "%s/%s" % (root, path))
    for path in changes["deleted"]:
        if os.path.lexists("%s/%s" % (root, path)):
            os.unlink("%s/%s" % (root, path))
    for directory, _, names in os.walk(result + "/tree"):
        for name in names:
            path = os.path.relpath(os.path.join(directory, name), result + "/tree")
            written.add(path)
            replace("%s/%s" % (root, path))
            shutil.copy(os.path.join(directory, name), "%s/%s" % (root, path))
    for path, target in changes["links"].items():
        replace("%s/%s" % (root, path))
        os.symlink(target, "%s/%s" % (root, path))
    # Make shouldn't consider any of these outdated. Bonanza may not retain their times.
    for directory, directories, names in os.walk(root):
        for name in directories + names:
            full = os.path.join(directory, name)
            if not os.path.islink(full):
                os.utime(full, (build_element.SOURCE_TIME, build_element.SOURCE_TIME))
    return set(changes["copies"].values()), written


def replace(path):
    if os.path.lexists(path):
        os.unlink(path)
    os.makedirs(os.path.dirname(path), exist_ok=True)


if __name__ == "__main__":
    introspect.main(Configuration)
