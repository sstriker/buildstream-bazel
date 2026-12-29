"""Builds an element with all that is in its sandbox, and finds out what it needs.

    find_needed.py [--record=...] <interfaces.json> <needed.json> <element.json> <sources> <project> <rootfs> <output> [<name>=<path>...]

This is for elements that needed.json doesn't have yet. partial_build.py could find
out as well, but has to start again each time that a placeholder gets used. Here,
nothing is a placeholder. The build only keeps track of which files would have been,
if the elements that interfaces.json has the interfaces of were there as such. Next
time, partial_build.py can then use the interfaces of all others.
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

    def stage_placeholders(self):
        result = {}
        for name, path, _ in self.placeholders():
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
        return False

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
            full = "%s/%s" % (self.stage.root, partial_build.follow(self.stage.root, path))
            if os.path.isfile(full):
                with open(full, "rb") as f:
                    script = re.match(rb"#! *(/\S+)", f.read(256))
                if script:
                    result.add(os.fsdecode(script[1]))
        return sorted(result)

    def check(self, elements):
        self.found |= elements


def main():
    arguments, recording = sys.argv[1:], None
    if arguments[0].startswith("--record="):
        recording = [os.path.abspath(p) for p in arguments.pop(0).removeprefix("--record=").split(",")]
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
        artifacts[name] = Artifact(path, os.path.abspath(interface)) if interface else build_element.Artifact(path)
    with build_element.limited_output():
        build = Build(spec, *paths, artifacts, recording)
        build.execute()
    build_element.write(needed, json.dumps(sorted(build.found)))


if __name__ == "__main__":
    main()
