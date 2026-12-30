"""Builds an element like build_element.py, without having to build all that is in its sandbox.

    partial_build.py [--record=...] <element.json> <sources> <project> <rootfs> <output> [<name>=<path>...]

Paths are those of artifacts, or of interfaces as introspect.py describes. Most
elements only use a few of the others. The files that build-tracer lists as read
tell whether any is a placeholder. If so, the output is just needed.json, with the
names of the elements to pass artifacts of. That takes effect after the command
that did so, as it may be about to use others as well.

Otherwise the result is what it would have been with artifacts: commands have not
opened any placeholder, so can only have noticed that these files exist, or are
empty. The exception is ldconfig, which leaves empty libraries out of its cache.
That only matters to what lists this cache, as they are in the default directories.
"""

import json
import os
import shutil
import sys

import build_element
import interfaces


class Needed(Exception):
    """Elements of which commands need more than an interface."""


def follow(root, path):
    """Returns the path of a file relative to the root, without symlinks. Creates nothing."""
    remaining, result, links = path.split("/")[::-1], [], 0
    while remaining:
        name = remaining.pop()
        if name in ("", "."):
            continue
        if name == "..":
            del result[-1:]
            continue
        full = "/".join([root, *result, name])
        if links < 40 and os.path.islink(full):
            links += 1
            target = os.readlink(full)
            if target.startswith("/"):
                result = []
            remaining += target.split("/")[::-1]
            continue
        result.append(name)
    return "/".join(result)


def identity(path):
    status = os.lstat(path)
    return status.st_dev, status.st_ino


class PartialBuild(interfaces.Build):
    def __init__(self, *arguments):
        super().__init__(*arguments)
        # Names of elements by the identity of their placeholders.
        self.files = {}
        # Elements whose placeholders got used by integration commands.
        self.needed = set()
        if self.recording:
            shutil.copy(self.recording[0], self.directory + "/build-tracer")

    def stage_dependencies(self):
        super().stage_dependencies()
        self.files = {identity(path): name for path, name in self.stage_placeholders().items()}

    def integrate(self):
        try:
            super().integrate()
        except SystemExit:
            self.check(self.used() | self.needed)
            raise
        self.check(self.used() | self.needed)

    def use_jobserver(self):
        # A placeholder does not tell whether the tool has support for it.
        tools = build_element.JOBSERVER_TOOLS
        build_element.JOBSERVER_TOOLS = {
            tool: content for tool, content in tools.items() if not self.is_placeholder("/usr/bin/" + tool)}
        super().use_jobserver()
        build_element.JOBSERVER_TOOLS = tools

    def is_placeholder(self, path):
        full = "%s/%s" % (self.stage.root, follow(self.stage.root, path))
        return os.path.isfile(full) and identity(full) in self.files

    def run(self, command, environment, directory, wrapper=()):
        if not self.files:
            super().run(command, environment, directory, wrapper)
        elif not wrapper:
            # Integration commands of other elements. ldconfig opens all libraries,
            # but skips empty ones, so go by those that get loaded instead.
            reads = self.directory + "/reads.json"
            try:
                self.run_logged(command, environment, directory, [
                    self.DIRECTORY + "/build-tracer", "--out", self.DIRECTORY + "/trace",
                    "--out-reads", self.DIRECTORY + "/reads.json", "--source-root", "/nonexistent", "--"])
            finally:
                self.needed |= self.read(reads, libraries=False)
        else:
            reads = self.tmp + "/reads.json"
            try:
                super().run(command, environment, directory, wrapper)
            except SystemExit:
                self.check(self.read(reads))
                raise
            self.check(self.read(reads))

    def read(self, reads, libraries=True):
        """Returns the elements of which a command read placeholders, given what build-tracer lists."""
        if not os.path.exists(reads):
            return set()
        with open(reads, encoding="utf-8") as f:
            reads = json.load(f)
        result, queue = set(), []
        for path in reads:
            full = "%s/%s" % (self.stage.root, follow(self.stage.root, path))
            name = self.files.get(identity(full)) if os.path.isfile(full) else None
            library = interfaces.LIBRARY.fullmatch(path)
            if name and (libraries or not library):
                result.add(name)
                if library:
                    queue.append(name)
        # What uses a library also reads the ones that this needs, once it is there.
        while queue:
            for name in self.artifacts[queue.pop()].uses:
                if name not in result and isinstance(self.artifacts.get(name), interfaces.Interface):
                    result.add(name)
                    queue.append(name)
        return result

    def check(self, elements):
        if elements:
            raise Needed(sorted(elements))

    def collect(self, root):
        # Commands can also link to files, or move them.
        if self.files:
            self.check({
                self.files[key]
                for directory, _, names in os.walk(root)
                for key in (identity(os.path.join(directory, name)) for name in names)
                if key in self.files})
        super().collect(root)


def execute(build):
    """Builds the element. Returns whether that didn't need more than an interface of others."""
    try:
        build.execute()
    except Needed as needed:
        build_element.log("Needs to be built: %s" % " ".join(needed.args[0]))
        build.write_needed(needed.args[0])
        shutil.rmtree(build.tmp, ignore_errors=True)
        return False
    return True


def main():
    arguments, recording = sys.argv[1:], None
    if arguments[0].startswith("--record="):
        recording = [os.path.abspath(p) for p in arguments.pop(0).removeprefix("--record=").split(",")]
    element, *paths = arguments[:5]
    with open(element, encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    paths = [os.path.abspath(path) for path in paths]
    for directory in [paths[-1]] + (recording[1:] if recording else []):
        os.makedirs(directory, exist_ok=True)
    with build_element.limited_output():
        execute(PartialBuild(spec, *paths, interfaces.load_all(arguments[5:]), recording))


if __name__ == "__main__":
    main()
