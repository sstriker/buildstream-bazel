"""Runs commands of an element without having to build all that is in its sandbox.

This has the same as internal/bstbuild/partial.go, for scripts that are not programs yet.
See there for how that works.
"""

import json
import os
import shutil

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
