"""Builds an element, and finds out which others it needs more than an interface of.

    find_needed.py [--record=...] [--integration=...] <interfaces.json> <needed.json> <element.json> <sources> <project> <rootfs> <output> [<name>=<path>...]

This is for elements that needed.json doesn't tell all about yet. partial_build.py could
find out as well, but has to start again each time that a placeholder gets used. Here,
the elements that interfaces.json has the interfaces of are there as built. The build
only keeps track of which files would have been a placeholder. Next time,
partial_build.py can then use the interfaces of those that needed.json doesn't get.

Others may be there as an interface. This does the same as partial_build.py for these,
and for what integration commands create.
"""

import json
import os
import re
import sys

import build_element
import interfaces
import partial_build


# Paths don't get escaped, other than quotes and characters that aren't printable.
EXECUTED = re.compile(r'^(?:cwd:"([^"]*)" +)?execve\("([^"]*)"', re.M)


class Artifact(interfaces.Interface):
    """An artifact, that knows which of its files are placeholders in the interface."""

    def __init__(self, path, interface):
        super().__init__(interface)
        build_element.Artifact.__init__(self, path)
        # As libraries are there, those that they need get read as well, if at all.
        self.uses = []


class Build(partial_build.PartialBuild):
    def __init__(self, *arguments):
        super().__init__(*arguments)
        self.found = set()
        self.tracked = {name for name, artifact in self.artifacts.items() if isinstance(artifact, Artifact)}

    def stage_placeholders(self):
        all_placeholders = list(self.placeholders())
        self.placeholders = lambda: [p for p in all_placeholders if p[0] not in self.tracked]
        result = super().stage_placeholders()
        self.placeholders = lambda: all_placeholders
        for name, path, _ in all_placeholders:
            if name not in self.tracked:
                continue
            full = self.stage.locate(path)
            # Another element may have replaced it.
            if os.path.isfile(full) and self.provides(name, full):
                result[full] = name
        return result

    def provides(self, name, full):
        for location, names in self.spec["layout"]:
            if name in names:
                path = os.path.relpath(full, "%s/%s" % (self.stage.root, self.stage.directory(location)))
                candidate = "%s/files/%s" % (self.artifacts[name].path, path)
                if os.path.exists(candidate) and os.path.samefile(candidate, full):
                    return True
        return False

    def is_placeholder(self, path):
        full = "%s/%s" % (self.stage.root, interfaces.follow(self.stage.root, path))
        return super().is_placeholder(path) and self.files[interfaces.identity(full)] not in self.tracked

    def run(self, command, environment, directory, wrapper=()):
        super().run(command, environment, directory, wrapper)
        if self.files:
            inside = wrapper[wrapper.index("--out") + 1] if wrapper else self.DIRECTORY + "/trace"
            executed = self.tmp + "/executed.json"
            build_element.write(executed, json.dumps(self.executed(self.tmp + inside.removeprefix("/tmp"))))
            self.check(self.read(executed))

    def executed(self, trace):
        """Returns the paths of executed programs. The kernel opens these, so build-tracer doesn't list them as read."""
        with open(trace, encoding="utf-8", errors="replace") as f:
            result = {os.path.join(directory or "/", path) for directory, path in EXECUTED.findall(f.read())}
        for path in list(result):
            full = "%s/%s" % (self.stage.root, interfaces.follow(self.stage.root, path))
            if os.path.isfile(full):
                with open(full, "rb") as f:
                    script = re.match(rb"#! *(/\S+)", f.read(256))
                if script:
                    result.add(os.fsdecode(script[1]))
        return sorted(result)

    def check(self, elements):
        self.found |= elements & self.tracked
        super().check(elements - self.tracked)


def main():
    arguments = sys.argv[1:]
    options = partial_build.parse_options(arguments)
    recording = options["record"]
    with open(arguments[0], encoding="utf-8") as f:
        interface_paths = json.load(f)
    needed = os.path.abspath(arguments[1])
    with open(arguments[2], encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    paths = [os.path.abspath(path) for path in arguments[3:7]]
    for directory in [paths[-1]] + (recording[1:] if recording else []):
        os.makedirs(directory, exist_ok=True)
    artifacts = {}
    for name, path in (argument.split("=", 1) for argument in arguments[7:]):
        path = os.path.abspath(path)
        interface = interface_paths.get(name)
        artifacts[name] = Artifact(path, os.path.abspath(interface)) if interface else interfaces.load(path)
    with build_element.limited_output():
        build = Build(spec, *paths, artifacts, recording)
        if options["integration"]:
            build.use_integration(options["integration"][0], options["integration"][1:])
        if not partial_build.execute(build):
            return
    build_element.write(needed, json.dumps(sorted(build.found)))


if __name__ == "__main__":
    main()
