"""Converts an element by asking its build system what it would build.

    introspect.py <converter> <element.json> <sources> <project> <rootfs> <output> [<name>=<artifact>...]

This runs the commands of the element in the sandbox that build_element.py
describes, but with the converter in place of the build system. That thereby
gets the same arguments, environment and dependencies. Commands stop once it is
done, so nothing gets compiled.

The output is a directory that contains:

    build_files.json    contents of BUILD files, by their directory
    report.json         what the converter reports, such as the main targets
    failure.json        why the element can't be converted, instead of the others
"""

import json
import os
import shlex
import shutil
import sys

import build_element

# Inside of the sandbox.
DIRECTORY = "/tmp/introspection"

# What build systems get replaced by. They still have to do anything else.
CARGO = """\
#!/bin/sh
for argument; do
    case "$argument" in
    build|b|install)
        # Commands may continue after a failure. The first conversion counts.
        [ -e {0}/status ] && exit 113
        {0}/convert-element-cargo --cargo={1} --source-root={2} --directory="$PWD" --out-root={0}/files \\
            --out-report={0}/report.json --out-failure={0}/failure.json -- "$@"
        echo $? > {0}/status
        exit 113
        ;;
    -*|+*) ;;
    *) break ;;
    esac
done
exec {1} "$@"
"""

WRAPPERS = {"convert-element-cargo": ("cargo", CARGO)}


class Introspection(build_element.Build):
    def __init__(self, converter, *arguments):
        super().__init__(*arguments)
        self.converter = converter

    def run(self, command, environment, directory, wrapper=()):
        try:
            super().run(command, environment, directory, wrapper)
        except SystemExit:
            if not self.finished():
                raise

    def finished(self):
        return os.path.exists(self.tmp + "/introspection/status")

    def execute(self):
        spec = self.spec
        self.stage_dependencies()
        self.integrate()
        for path in ("/proc", "/dev", "/tmp", spec["directory"], spec["install-root"]):
            self.stage.directory(path)
        self.stage_sources(spec["build-root"])
        self.stage.directory(spec["directory"])
        directory = self.tmp + "/introspection"
        os.makedirs(directory + "/bin")
        shutil.copy(self.converter, directory)
        tool, script = WRAPPERS[os.path.basename(self.converter)]
        with open("%s/bin/%s" % (directory, tool), "w", encoding="utf-8") as f:
            f.write(script.format(DIRECTORY, "/usr/bin/" + tool, shlex.quote(spec["build-root"])))
        os.chmod(f.name, 0o755)
        environment = dict(spec["public"]["environment"])
        environment["PATH"] = "%s/bin:%s" % (DIRECTORY, environment.get("PATH", "/usr/bin:/usr/sbin"))
        for command in spec["commands"]:
            self.run(command, environment, spec["directory"])
            if self.finished():
                break
        else:
            build_element.write(directory + "/failure.json", json.dumps(
                {"tier": 1, "code": "build-system-not-used", "message": "No command runs %s" % tool}))
        self.collect(directory)

    def collect(self, directory):
        if os.path.exists(directory + "/failure.json"):
            shutil.copy(directory + "/failure.json", self.output)
            return
        with open(directory + "/status", encoding="utf-8") as f:
            if f.read().strip() != "0":
                sys.exit("The converter failed")
        shutil.copy(directory + "/report.json", self.output)
        files = {}
        for path, _, names in os.walk(directory + "/files"):
            if "BUILD.bazel" in names:
                with open(path + "/BUILD.bazel", encoding="utf-8") as f:
                    files[os.path.relpath(path, directory + "/files")] = f.read()
        build_element.write(self.output + "/build_files.json", json.dumps(files, indent=0, sort_keys=True))


def main():
    converter, element, sources, project, rootfs, output, *artifacts = sys.argv[1:]
    with open(element, encoding="utf-8") as f:
        spec = json.load(f)
    os.umask(0o022)
    os.makedirs(output)
    with build_element.limited_output():
        introspection = Introspection(
            converter, spec, *map(os.path.abspath, (sources, project, rootfs, output)),
            {name: build_element.Artifact(os.path.abspath(path)) for name, path in (a.split("=", 1) for a in artifacts)})
        introspection.execute()
        shutil.rmtree(introspection.tmp, ignore_errors=True)


if __name__ == "__main__":
    main()
