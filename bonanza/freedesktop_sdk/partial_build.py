"""Builds an element like build_element.py, without having to build all that is in its sandbox.

    partial_build.py [--record=...] [--integration=...] <element.json> <sources> <project> <rootfs> <output> [<name>=<path>...]

Paths are those of artifacts, or of interfaces as introspect.py describes. Most
elements only use a few of the others. The files that build-tracer lists as read
tell whether any is a placeholder. If so, the output is just needed.json, with the
names of the elements to pass artifacts of. That takes effect after the command
that did so, as it may be about to use others as well.

The option for integration is the directory with integration-replay, the plan, and what
has to run nevertheless, separated by commas. See interfaces.py.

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


class PartialBuild(interfaces.Build):
    def __init__(self, *arguments):
        super().__init__(*arguments)
        # Names of elements by the identity of their placeholders. The same goes
        # for programs whose output that integration commands left out.
        self.files = {}
        # Elements whose placeholders got used by integration commands.
        self.needed = set()
        if self.recording:
            shutil.copy(self.recording[0], self.directory + "/build-tracer")

    def stage_dependencies(self):
        super().stage_dependencies()
        self.files = {interfaces.identity(path): name for path, name in self.stage_placeholders().items()}

    def integrate(self):
        try:
            super().integrate()
        except SystemExit:
            self.check(self.used() | self.needed)
            raise
        self.check(self.used() | self.needed)
        self.files |= {interfaces.identity(path): name for path, name in self.integrated.items()}

    def use_jobserver(self):
        # A placeholder does not tell whether the tool has support for it.
        tools = build_element.JOBSERVER_TOOLS
        build_element.JOBSERVER_TOOLS = {
            tool: content for tool, content in tools.items() if not self.is_placeholder("/usr/bin/" + tool)}
        super().use_jobserver()
        build_element.JOBSERVER_TOOLS = tools

    def is_placeholder(self, path):
        full = "%s/%s" % (self.stage.root, interfaces.follow(self.stage.root, path))
        return os.path.isfile(full) and interfaces.identity(full) in self.files

    def run(self, command, environment, directory, wrapper=()):
        if not self.files and not self.integration_tools:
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
                self.needed |= self.read(reads, integrates=True)
        else:
            reads = self.tmp + "/reads.json"
            try:
                super().run(command, environment, directory, wrapper)
            except SystemExit:
                self.check(self.read(reads))
                raise
            self.check(self.read(reads))

    def read(self, reads, integrates=False):
        """Returns the elements of which a command read placeholders, given what build-tracer lists."""
        if not os.path.exists(reads):
            return set()
        with open(reads, encoding="utf-8") as f:
            reads = json.load(f)
        result, queue = set(), []
        for path in reads:
            full = "%s/%s" % (self.stage.root, interfaces.follow(self.stage.root, path))
            name = self.files.get(interfaces.identity(full)) if os.path.isfile(full) else None
            if integrates and self.integration_tools and not name:
                # An earlier command may have created it.
                name = self.integration_placeholder(full)
            library = interfaces.LIBRARY.fullmatch(path)
            if name and not (integrates and library):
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
                for key in (interfaces.identity(os.path.join(directory, name)) for name in names)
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


def parse_options(arguments):
    """Removes options from the arguments, and returns these."""
    result = {"record": None, "integration": None}
    while arguments[0].startswith("--"):
        name, _, value = arguments.pop(0)[2:].partition("=")
        result[name] = value.split(",")
    if result["record"]:
        result["record"] = [os.path.abspath(p) for p in result["record"]]
    if result["integration"]:
        tools, plan, *actual = result["integration"]
        result["integration"] = {"actual": actual, "plan": plan, "tools": tools}
    return result


def main():
    arguments = sys.argv[1:]
    options = parse_options(arguments)
    recording = options["record"]
    element, *paths = arguments[:5]
    with open(element, encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    paths = [os.path.abspath(path) for path in paths]
    for directory in [paths[-1]] + (recording[1:] if recording else []):
        os.makedirs(directory, exist_ok=True)
    with build_element.limited_output():
        build = PartialBuild(spec, *paths, interfaces.load_all(arguments[5:]), recording)
        if options["integration"]:
            build.use_integration(options["integration"])
        execute(build)


if __name__ == "__main__":
    main()
