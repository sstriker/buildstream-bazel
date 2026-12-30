"""Finds out which toolchains there are in the sandbox of an element.

    inspect_toolchains.py <recognize-toolchain> <element.json> <rootfs> <output.json> <element>=<artifact>...

The JSON file has the "layout" of the element and its "environment". This asks all
compilers in the sandbox, whether or not the element uses them. The output is that of
recognize-toolchain, which has the elements that each toolchain is from.
"""

import json
import os
import re
import shlex
import shutil
import sys

import build_element

# Like the names of drivers in converter/internal/toolchain/recognize.
DRIVER = re.compile(r"(.*-)?(cc|c89|c99|gcc|clang|c\+\+|g\+\+|clang\+\+)(-\d[\d.]*)?")
PROGRAMS = re.compile(r"(.*/)?s?bin")


class Inspection(build_element.Build):
    def owners(self):
        """Returns the element that each file is from. Those that commands wrote aren't from any."""
        origins = {}
        for name, artifact in self.artifacts.items():
            for path in artifact.files():
                status = os.lstat("%s/files/%s" % (artifact.path, path))
                origins.setdefault((status.st_dev, status.st_ino), name)
        result, links = {}, {}
        for location, names in self.spec["layout"]:
            for name in names:
                for path in self.artifacts[name].links:
                    # Its directory can be a link too, such as /lib.
                    full = self.stage.locate("%s/%s" % (location.rstrip("/"), path))
                    links[os.path.relpath(full, self.stage.root)] = name
        for directory, _, _ in os.walk(self.stage.root):
            for entry in os.scandir(directory):
                path = os.path.relpath(entry.path, self.stage.root)
                status = entry.stat(follow_symlinks=False)
                name = links.get(path) if entry.is_symlink() else origins.get((status.st_dev, status.st_ino))
                if name:
                    result["/" + path] = name
        return result

    def drivers(self):
        result = []
        for directory, _, names in sorted(os.walk(self.stage.root)):
            path = os.path.relpath(directory, self.stage.root)
            if PROGRAMS.fullmatch(path):
                result += ["/%s/%s" % (path, name) for name in sorted(names) if DRIVER.fullmatch(name)]
        return result

    def execute(self):
        self.stage_dependencies()
        self.integrate()
        for path in ("/proc", "/dev", "/tmp"):
            self.stage.directory(path)
        drivers = self.drivers()
        if not drivers:
            build_element.write(self.output, "[]\n")
            return
        build_element.write(self.tmp + "/owners.json", json.dumps(self.owners()))
        shutil.copy(self.spec["tool"], self.tmp + "/recognize-toolchain")
        self.run(shlex.join([
            "/tmp/recognize-toolchain", "inspect", "--runnable",
            "--owners", "/tmp/owners.json", "--out", "/tmp/toolchains.json", *drivers,
        ]), self.spec["environment"], "/")
        shutil.copyfile(self.tmp + "/toolchains.json", self.output)
        shutil.rmtree(self.tmp, ignore_errors=True)


def main():
    tool, element, rootfs, output, *artifacts = sys.argv[1:]
    with open(element, encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    spec["tool"] = os.path.abspath(tool)
    artifacts = [a.split("=", 1) for a in artifacts]
    artifacts = {name: build_element.Artifact(os.path.abspath(path)) for name, path in artifacts}
    with build_element.limited_output():
        Inspection(spec, None, None, os.path.abspath(rootfs), os.path.abspath(output), artifacts).execute()


if __name__ == "__main__":
    main()
