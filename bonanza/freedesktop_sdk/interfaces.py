"""Has elements in a sandbox of which only the interface is there.

See introspect.py for what an interface is. It takes the place of an artifact, as
long as nothing needs what is in the files that are placeholders.
"""

import collections
import glob
import json
import os
import re
import shlex

import build_element
import narrow

LIBRARY = re.compile(r"(?:.*/)?lib([^/]+?)\.(?:a|so(?:\.[^/]*)?)")
HEADER = "placeholder of "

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

    def __init__(self, *arguments):
        super().__init__(*arguments)
        self.directory = self.tmp + self.DIRECTORY.removeprefix("/tmp")
        os.mkdir(self.directory)

    def run_logged(self, command, environment, directory, wrapper=()):
        """Runs a command, for used() to tell which placeholders of libraries it loads."""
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

    def used(self):
        """Returns the elements of which programs or libraries that are placeholders got used."""
        result = set()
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
        build_element.write(self.output + "/needed.json", json.dumps(sorted(elements)))
