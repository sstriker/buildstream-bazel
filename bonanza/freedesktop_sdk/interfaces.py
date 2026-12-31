"""Has elements in a sandbox of which only the interface is there.

See introspect.py for what an interface is. It takes the place of an artifact, as
long as nothing needs what is in the files that are placeholders.

The same goes for what integration commands of these elements write. Most of these
create an index of what is in the sandbox, that hardly any build reads. With the option
"integration", placeholders take the place of these files as well. If something reads
one, needed.json has "integration:" and the name of the program that creates it, for
that to run the next time, and the elements that this needs.

The option has these fields:

    tools   a directory with build-tracer, and either integration-stand-in, which finds
            out which files programs would create, or integration-replay
    plan    for the latter, the output of integration_plan.py, which has these files
    actual  "integration:" and the name of each program that has to run nevertheless
"""

import collections
import glob
import json
import os
import re
import shlex
import shutil
import subprocess

import build_element
import namespaces
import narrow

LIBRARY = re.compile(r"(?:.*/)?lib([^/]+?)\.(?:a|so(?:\.[^/]*)?)")
HEADER = "placeholder of "
INTEGRATION = "integration:"
# What precedes either "description" or "repository": see the option git of narrow.py.
GIT = "git:"
INTEGRATED = re.compile(re.escape(INTEGRATION) + r"[\w.+-]+")

# In place of programs that need to be built.
PROGRAM = """\
#!/bin/sh
echo {1} >> {0}/used_programs
echo "{1} is a placeholder" >&2
exit 127
"""


class Interface(build_element.Artifact):
    """What an element installs, with placeholders for what needs to be built."""

    def __init__(self, path):
        super().__init__(path)
        with open(path + "/placeholders.json", encoding="utf-8") as f:
            self.placeholders = json.load(f)
        with open(path + "/uses.json", encoding="utf-8") as f:
            self.uses = json.load(f)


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


def load(path):
    interface = os.path.exists(path + "/placeholders.json")
    return (Interface if interface else build_element.Artifact)(path)


def load_all(arguments):
    """Returns the elements that arguments of the form <name>=<path> refer to."""
    return {name: load(os.path.abspath(path)) for name, path in (a.split("=", 1) for a in arguments)}


def write_program(path, script):
    with open(path, "w", encoding="utf-8") as f:
        f.write(script)
    os.chmod(path, 0o755)


class Build(build_element.Build):
    # Where placeholders and the dynamic loader tell what gets used, inside of the sandbox.
    DIRECTORY = "/tmp/interfaces"

    # The dynamic loader logs which libraries it looks for.
    LOG_LIBRARIES = {"LD_DEBUG": "files", "LD_DEBUG_OUTPUT": DIRECTORY + "/loaded"}

    # It keeps that file open for as long as the process exists. If a script redirects the
    # same descriptor to its output, that gets the messages. So don't have it be one of
    # those that scripts can refer to.
    OCCUPY_DESCRIPTORS = ("/bin/sh", "-c", "exec %s; exec \"$@\"" % " ".join("%d</dev/null" % i for i in range(3, 10)), "sh")

    TOOL_DIRECTORIES = ("/usr/bin", "/usr/sbin")

    # Programs that have to run in any case. Without the cache of the dynamic loader,
    # programs may not find libraries that aren't placeholders.
    ALWAYS_ACTUAL = frozenset({"ldconfig"})

    def __init__(self, *arguments):
        super().__init__(*arguments)
        self.directory = self.tmp + self.DIRECTORY.removeprefix("/tmp")
        os.mkdir(self.directory)
        # Where the tools for integration commands are, if these are to be used.
        self.integration_tools = None
        # What these created before, unless they are to find out.
        self.integration_plan = None
        # Programs that they aren't to take the place of.
        self.integration_actual = set()
        # What they created, with what to report if something reads that.
        self.integrated = {}
        self.marked_runs = 0

    def use_integration(self, options):
        """Has integration commands write placeholders. See above for the options."""
        # Otherwise there is no telling what reads these.
        if namespaces.available():
            self.integration_tools = os.path.abspath(options["tools"])
            self.integration_actual = self.ALWAYS_ACTUAL | {name.removeprefix(INTEGRATION) for name in options["actual"]}
            self.integration_plan = options.get("plan") and os.path.abspath(options["plan"])

    def integration_stand_in(self):
        """Returns the name of the tool to use, and those of the programs that it can take the place of."""
        if not self.integration_plan:
            tools = subprocess.run(
                [self.integration_tools + "/integration-stand-in", "--tools"], stdout=subprocess.PIPE, check=True)
            return "integration-stand-in", tools.stdout.decode().split()
        shutil.copy(self.integration_plan, self.directory + "/plan.json")
        with open(self.integration_plan, encoding="utf-8") as f:
            return "integration-replay", sorted({step["tool"] for step in json.load(f)})

    def integrate(self):
        if not self.integration_tools:
            super().integrate()
            return
        tool, programs = self.integration_stand_in()
        for name in ("build-tracer", tool):
            if not os.path.exists("%s/%s" % (self.directory, name)):
                shutil.copy("%s/%s" % (self.integration_tools, name), self.directory)
        build_element.write(self.directory + "/marker", narrow.MARKER)
        stand_in, replaced = "%s/%s" % (self.DIRECTORY, tool), []
        for name in programs:
            for directory in self.TOOL_DIRECTORIES:
                path = self.stage.locate("%s/%s" % (directory, name))
                # One directory can be a symlink to the other.
                if name not in self.integration_actual and os.path.lexists(path) and path not in replaced:
                    os.rename(path, path + ".actual")
                    os.symlink(stand_in, path)
                    replaced.append(path)
        try:
            super().integrate()
        finally:
            # The build itself may use these as well.
            for path in replaced:
                if os.path.islink(path) and os.readlink(path) == stand_in:
                    os.unlink(path)
                    os.rename(path + ".actual", path)
        if os.path.exists(self.directory + "/integration"):
            with open(self.directory + "/integration", encoding="utf-8") as f:
                for invocation in map(json.loads, f):
                    for path in invocation["files"]:
                        full = "%s/%s" % (self.stage.root, follow(self.stage.root, path))
                        # Others may have deleted or replaced it.
                        name = self.integration_placeholder(full)
                        if name:
                            self.integrated[full] = name

    @staticmethod
    def integration_placeholder(path):
        """Returns what to report if a file is such a placeholder, or a copy of one."""
        if os.path.islink(path) or not os.path.isfile(path):
            return None
        with open(path, "rb") as f:
            line = f.readline(200)
        prefix = (narrow.MARKER + INTEGRATION).encode()
        return line[len(narrow.MARKER):].decode().strip() if line.startswith(prefix) else None

    def track_marked(self):
        """Returns what to run a command with for used() to tell which of these it reads."""
        self.marked_runs += 1
        return [
            self.DIRECTORY + "/build-tracer", "--marker", narrow.MARKER,
            "--out-marked", "%s/%d.marked" % (self.DIRECTORY, self.marked_runs), "--"]

    def marked(self):
        """Returns the names that follow the marker of files that commands read."""
        result = set()
        for path in glob.glob(self.directory + "/*.marked"):
            with open(path, encoding="utf-8") as f:
                result.update(json.load(f))
        return result

    def run_logged(self, command, environment, directory, wrapper=()):
        """Runs a command, for used() to tell which placeholders of libraries it loads."""
        if not wrapper and (self.integrated or os.path.exists(self.directory + "/integration")):
            wrapper = self.track_marked()
        build_element.Build.run(
            self, command, environment | self.LOG_LIBRARIES, directory, [*wrapper, *self.OCCUPY_DESCRIPTORS])

    def placeholders(self):
        """Yields the names of elements, with paths and kinds of their placeholders."""
        for location, names in self.spec["layout"]:
            for name in names:
                artifact = self.artifacts[name]
                if isinstance(artifact, Interface):
                    for path, kind in artifact.placeholders.items():
                        yield name, location.rstrip("/") + "/" + path, kind

    def stage_placeholders(self):
        """Has placeholders tell that they get used, for those that can.

        Returns the path of each, with the name of its element.
        """
        result = {}
        for name, path, kind in self.placeholders():
            full = self.stage.locate(path)
            # Another element may have replaced it.
            if not os.path.isfile(full) or os.path.getsize(full):
                continue
            result[full] = name
            if kind == "program" or kind == "link" and "/bin/" in path:
                os.unlink(full)
                write_program(full, PROGRAM.format(self.DIRECTORY, shlex.quote(name)))
            elif re.search(r"\.(h|hh|hpp|hxx)$", path) or narrow.CODE.fullmatch(path):
                os.unlink(full)
                build_element.write(full, "#error %s%s\n" % (HEADER, name))
        return result

    def libraries(self):
        """Returns the elements that provide libraries which are placeholders, by file name."""
        result = collections.defaultdict(set)
        for name, path, kind in self.placeholders():
            if kind in ("library", "link"):
                result[os.path.basename(path)].add(name)
        for name in {name for _, names in self.spec["layout"] for name in names}:
            if isinstance(self.artifacts[name], Interface):
                for path in filter(LIBRARY.fullmatch, self.artifacts[name].links):
                    result[os.path.basename(path)].add(name)
        return result

    def read_integrated(self, reads):
        """Returns what to report for the files that build-tracer lists as read."""
        if not self.integrated or not os.path.exists(reads):
            return set()
        with open(reads, encoding="utf-8") as f:
            paths = {"%s/%s" % (self.stage.root, follow(self.stage.root, path)) for path in json.load(f)}
        return {self.integrated[path] for path in paths & self.integrated.keys()}

    def used(self):
        """Returns the elements of which programs or libraries that are placeholders got used.

        That includes those that integration commands need, in case of such placeholders."""
        result = {name for name in self.marked() if name.startswith(INTEGRATION)}
        if os.path.exists(self.directory + "/used_programs"):
            with open(self.directory + "/used_programs", encoding="utf-8") as f:
                result.update(f.read().split("\n"))
        libraries = self.libraries()
        for path in glob.glob(self.directory + "/loaded.*"):
            with open(path, encoding="utf-8", errors="replace") as f:
                for library in set(re.findall(r"file=(\S+) \[", f.read())):
                    result |= libraries[os.path.basename(library)]
        result.discard("")
        return result

    def write_needed(self, elements):
        """Writes the names of elements to build, and of programs that integration commands have to run."""
        # The latter need these elements, and the ones with libraries that they use.
        programs = {
            "%s/%s" % (directory, name.removeprefix(INTEGRATION))
            for directory in self.TOOL_DIRECTORIES for name in elements if name.startswith(INTEGRATION)}
        if GIT + "repository" in elements:
            programs |= {directory + "/git" for directory in self.TOOL_DIRECTORIES}
        queue = [name for name, path, _ in self.placeholders() if path in programs]
        elements = set(elements)
        while queue:
            name = queue.pop()
            if name not in elements and isinstance(self.artifacts.get(name), Interface):
                elements.add(name)
                queue += self.artifacts[name].uses
        build_element.write(self.output + "/needed.json", json.dumps(sorted(elements)))
