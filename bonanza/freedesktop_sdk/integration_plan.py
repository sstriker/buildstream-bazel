"""Finds out which files integration commands create in the sandbox of an element.

    integration_plan.py <options.json> <rootfs> <output> [<name>=<path>...]

The options are the element, and those for integration commands. See interfaces.py.
Paths are as for partial_build.py. As there, the output is just needed.json if a
command needs more than an interface. Otherwise it is plan.json, with for each program
that integration-stand-in took the place of:

    tool         its name
    arguments    its arguments
    cwd          the directory that it ran in
    files        the paths of what it creates
    directories  the paths of directories in which only the program knows what it creates

Neither builds nor converters need more than this list to have these files in their
sandbox, as placeholders. So they only depend on the output of this script. An edit of
integration-stand-in, or of a definition that it has, only repeats them if that changes.

The exit code is 2 if integration-stand-in itself failed, as opposed to a command.
"""

import json
import os
import shutil
import sys

import build_element
import interfaces
import partial_build


class Plan(partial_build.PartialBuild):
    def __init__(self, options, rootfs, output, artifacts):
        super().__init__(options["element"], None, None, rootfs, output, artifacts)
        self.use_integration(options["integration"])

    def integrate(self):
        try:
            super().integrate()
        finally:
            # Commands may have ignored that.
            if os.path.exists(self.directory + "/errors"):
                with open(self.directory + "/errors", encoding="utf-8") as f:
                    build_element.log("integration-stand-in failed: " + f.read())
                sys.exit(2)

    def execute(self):
        # Without user namespaces, nothing replaces programs.
        if self.integration_tools:
            self.stage_dependencies()
            self.integrate()
        steps = []
        if os.path.exists(self.directory + "/integration"):
            with open(self.directory + "/integration", encoding="utf-8") as f:
                for invocation in map(json.loads, f):
                    step = {
                        "arguments": invocation["argv"][1:],
                        "cwd": invocation["cwd"],
                        "directories": invocation["directories"] or [],
                        "files": invocation["files"] or [],
                        "tool": invocation["tool"],
                    }
                    if step not in steps:
                        steps.append(step)
        build_element.write(self.output + "/plan.json", json.dumps(steps, indent=0, sort_keys=True))
        shutil.rmtree(self.tmp, ignore_errors=True)


def main():
    options, rootfs, output, *artifacts = sys.argv[1:]
    with open(options, encoding="utf-8") as f:
        options = json.load(f)
    os.umask(0o022)
    output = os.path.abspath(output)
    os.makedirs(output)
    with build_element.limited_output():
        partial_build.execute(Plan(options, os.path.abspath(rootfs), output, interfaces.load_all(artifacts)))


if __name__ == "__main__":
    main()
