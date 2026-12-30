"""Converts the integration commands of an image, without building what it consists of.

    integration.py <options.json> <rootfs> <output> [<name>=<path>...]

An image is an element of type compose: it merges what others install, and runs the
integration commands of these on the result. This does so for their interfaces, with
integration-stand-in in place of the programs that create indexes. So, like for an
element that uses Make, it is a dry run: a shell runs the actual commands, and those that
move files or create symlinks have done their work. What remains are placeholders for
what the programs would write. For each there is an action, see index.py.

Paths are those of interfaces, or of artifacts if there is none or it doesn't suffice.
If it turns out that others don't either, the output is just needed.json, like that of
partial_build.py. Otherwise it has:

    image.json         what the image consists of
        directories    paths of these
        links          symlinks, with their target
        files          for each path either:
                       "element" and "path"  that an element installs it
                       "created"             that a command did, with its name in created/
                       "index" and "path"    that an action does, with its number
        indexes        the same as the last, for directories of which only the action
                       knows the contents
    indexes.json       a list with for each action:
        commands       what to run in turn, with "argv", "cwd" and "environment"
        outputs        paths of files and directories that these write
        reads          patterns of all that these read
        directories    those which match these
        links          the same for symlinks, with their target
        files          the same for files: either "input", the name in inputs/, or
                       "element" and "path", for what needs to be built
        elements       names of those that have the programs, and what these use
    created/ inputs/   the files that the above refers to
    unsupported.json   instead of all this, the reason why there are no such actions

The options are a JSON object with the "element", and "integration", which is that of
introspect.py.
"""

import collections
import json
import os
import re
import shutil
import struct
import sys

import build_element
import images
import interfaces
import partial_build


class Unsupported(Exception):
    """What prevents the commands from being separate actions."""


def needed_libraries(path):
    """Returns the names of the libraries that an ELF file links to, or None for other files."""
    with open(path, "rb") as f:
        data = f.read()
    if data[:6] != b"\x7fELF\x02\x01":
        return None
    offset, = struct.unpack_from("<Q", data, 0x20)
    size, count = struct.unpack_from("<HH", data, 0x36)
    segments = [struct.unpack_from("<IIQQQQQQ", data, offset + i * size) for i in range(count)]
    entries = []
    for kind, _, start, _, _, length, _, _ in segments:
        if kind == 2:  # PT_DYNAMIC
            entries = [struct.unpack_from("<QQ", data, i) for i in range(start, start + length, 16)]
    strings = next((value for tag, value in entries if tag == 5), 0)  # DT_STRTAB
    for kind, _, start, address, _, length, _, _ in segments:
        if kind == 1 and address <= strings < address + length:  # PT_LOAD
            strings += start - address
            break
    result = []
    for tag, value in entries:
        if tag == 0:  # DT_NULL
            break
        if tag == 1:  # DT_NEEDED
            result.append(data[strings + value:data.index(b"\0", strings + value)].decode())
    return result


def glob_regex(patterns):
    return re.compile("|".join(map(build_element.glob_to_regex, patterns)) or r"(?!)")


class DryIntegration(partial_build.PartialBuild):
    # Its output can be left for later as well, as nothing here uses it.
    ALWAYS_ACTUAL = frozenset()

    def __init__(self, options, rootfs, output, artifacts):
        super().__init__(options["element"], None, None, rootfs, output, artifacts)
        self.use_integration(options["integration"]["tools"], options["integration"]["actual"])
        if not self.integration_tools:
            raise Unsupported("There are no user namespaces")
        if any(location != "/" for location, _ in self.spec["layout"]):
            raise Unsupported("Elements are in another location")
        self.inputs = self.directory + "/inputs"
        os.mkdir(self.inputs)
        # The element that has a file, its path in there, and its size, by identity.
        self.origins = {}
        # The number of the action that writes a path, and what each of them does.
        self.by_output, self.indexes = {}, []

    def stage_dependencies(self):
        super().stage_dependencies()
        for name, artifact in self.artifacts.items():
            for path in artifact.files():
                full = "%s/files/%s" % (artifact.path, path)
                self.origins[interfaces.identity(full)] = name, path, os.path.getsize(full)
        # Others are in place of some placeholders.
        for name, path, _ in self.placeholders():
            full = self.stage.locate(path)
            if os.path.isfile(full) and not os.path.islink(full):
                self.origins.setdefault(interfaces.identity(full), (name, path.lstrip("/"), os.path.getsize(full)))

    def integrate(self):
        super().integrate()
        # What follows moves files elsewhere.
        invocations = self.invocations()
        for number, group in enumerate(self.group(invocations)):
            self.indexes.append(self.describe([invocations[i] for i in group]))
            self.by_output |= {path: number for path in self.indexes[number]["outputs"]}

    def read(self, reads, integrates=False):
        # As opposed to builds, there is no ldconfig that opens all libraries. Each program
        # reads what that would create, and does without if it isn't a cache of libraries.
        return (super().read(reads, integrates) | super().read(reads)) - {interfaces.INTEGRATION + "ldconfig"}

    def origin(self, path):
        """Returns the element that has a file, with its path in there, or None if a command wrote it."""
        name, original, size = self.origins.get(interfaces.identity(path), (None, None, None))
        return (name, original) if name and size == os.path.getsize(path) else None

    def is_actual(self, name, path):
        """Whether an element has the actual file, given its path in there."""
        artifact = self.artifacts[name]
        if not isinstance(artifact, interfaces.Interface):
            return True
        if not hasattr(artifact, "generated"):
            with open(artifact.path + "/generated.json", encoding="utf-8") as f:
                artifact.generated = json.load(f)
        return path not in artifact.placeholders and path not in artifact.generated

    # What programs use

    def providers(self, path):
        """Returns the elements that have a path, including any symlink it involves, and the actual path."""
        result, remaining, resolved = set(), path.strip("/").split("/")[::-1], []
        for _ in range(200):
            if not remaining:
                break
            component = remaining.pop()
            if component in ("", "."):
                continue
            if component == "..":
                del resolved[-1:]
                continue
            relative = "/".join([*resolved, component])
            full = "%s/%s" % (self.stage.root, relative)
            if os.path.islink(full):
                result.update(name for name, a in self.artifacts.items() if relative in a.links)
                target = os.readlink(full)
                if target.startswith("/"):
                    resolved = []
                remaining += target.split("/")[::-1]
            else:
                resolved.append(component)
        full = "/".join([self.stage.root, *resolved])
        origin = self.origin(full) if os.path.isfile(full) else None
        if origin:
            result.add(origin[0])
        return result, "/" + "/".join(resolved)

    def library_paths(self):
        """Returns where the sandbox has libraries, by file name."""
        result = collections.defaultdict(list)
        for name, artifact in self.artifacts.items():
            for path in [*artifact.files(), *artifact.links]:
                if interfaces.LIBRARY.fullmatch(path):
                    result[os.path.basename(path)].append((name, path))
        return result

    def elements_for(self, paths):
        """Returns the elements that programs or plugins need to run, including those that have them."""
        libraries, seen, result = self.library_paths(), set(), set()
        queue = ["/bin/sh", "/lib64/ld-linux-x86-64.so.2", *paths]
        while queue:
            path = queue.pop()
            if path in seen:
                continue
            seen.add(path)
            names, resolved = self.providers(path)
            result |= names
            origin = self.origin(self.stage.root + resolved) if os.path.isfile(self.stage.root + resolved) else None
            if not origin:
                continue
            name, original = origin
            if not self.is_actual(name, original):
                # There is no telling which of the libraries it uses.
                queue += ["/" + p for used in self.artifacts[name].uses if used in self.artifacts
                          for p in [*self.artifacts[used].files(), *self.artifacts[used].links]
                          if interfaces.LIBRARY.fullmatch(p) and not p.endswith(".a")]
                continue
            needed = needed_libraries(self.stage.root + resolved)
            if needed is None:
                queue += self.programs_in(self.stage.root + resolved)
            for library in needed or ():
                queue += ["/" + p for _, p in libraries[library]]
        return result

    def programs_in(self, path):
        """Returns the paths of all programs that a script could run, going by the words in there."""
        with open(path, "rb") as f:
            text = f.read()
        if not text.startswith(b"#!"):
            return []
        interpreter = text[2:].split(b"\n")[0].split()[:1]
        words = {w.decode() for w in re.findall(rb"[\w.+-]+", text)}
        candidates = ["%s/%s" % (d, w) for d in self.TOOL_DIRECTORIES for w in sorted(words)]
        return [i.decode() for i in interpreter] + [p for p in candidates if os.path.isfile(self.stage.locate(p))]

    # Results

    def invocations(self):
        try:
            with open(self.directory + "/integration", encoding="utf-8") as f:
                return [json.loads(line) for line in f]
        except FileNotFoundError:
            return []

    @staticmethod
    def written(path):
        """Returns the original path of a placeholder, or None if it is another file."""
        if not interfaces.Build.integration_placeholder(path):
            return None
        with open(path, encoding="utf-8") as f:
            return f.read().split("\n")[1]

    def group(self, invocations):
        """Returns lists of numbers of those that have to run together, in order."""
        groups, writes = [], {}
        for number, invocation in enumerate(invocations):
            uses = set(invocation["files"] + invocation["directories"])
            for file in invocation["inputs"]["files"].values():
                if "placeholder" in file:
                    uses.add(file["placeholder"])
            earlier = {id(writes[path]): writes[path] for path in uses if path in writes}
            group = sorted([number, *(n for g in earlier.values() for n in g)])
            groups = [g for g in groups if id(g) not in earlier] + [group]
            writes |= {path: group for n in group for path in invocations[n]["files"] + invocations[n]["directories"]}
        return groups

    def describe(self, invocations):
        """Returns an entry of indexes.json."""
        result = {
            "commands": [], "directories": set(), "files": {}, "links": {},
            "outputs": sorted({p for i in invocations for p in i["files"] + i["directories"]}),
            "reads": sorted({p for i in invocations for p in i["reads"]}),
        }
        programs, loads = [], glob_regex({p for i in invocations for p in i["loads"]})
        for invocation in invocations:
            inputs = invocation["inputs"]
            environment = dict(v.split("=", 1) for v in invocation["environment"])
            for name in self.LOG_LIBRARIES:
                environment.pop(name, None)
            result["commands"].append({"argv": invocation["argv"], "cwd": invocation["cwd"], "environment": environment})
            programs += ["%s/%s" % (d, invocation["tool"]) for d in self.TOOL_DIRECTORIES]
            result["directories"].update(inputs["directories"])
            files = {}
            for path, file in inputs["files"].items():
                described = self.describe_input(path, file)
                if described:
                    files[path] = described
            for name, values in ("files", files), ("links", inputs["links"]):
                if any(result[name].get(path, value) != value for path, value in values.items()):
                    raise Unsupported("Commands change what %s reads" % invocation["tool"])
                result[name] |= values
        result["directories"] = sorted(result["directories"])
        plugins = [path for path, file in result["files"].items() if "element" in file and loads.fullmatch(path)]
        result["elements"] = sorted(self.elements_for(programs + plugins))
        return result

    def describe_input(self, path, file):
        """Returns what files of indexes.json has for a file, or None if it's from an earlier command."""
        name, original, size = self.origins.get((file["device"], file["inode"]), (None, None, None))
        if name:
            if not self.is_actual(name, original):
                return {"element": name, "path": original}
            source = "%s/files/%s" % (self.artifacts[name].path, original)
            if os.path.getsize(source) != size:
                raise Unsupported("Commands change " + path)
        elif "placeholder" in file:
            return None
        elif "copy" in file:
            source = "%s/%s" % (self.inputs, file["copy"])
        else:
            raise Unsupported("There is no telling what %s is" % path)
        return {"input": self.store("inputs", source)}

    def store(self, directory, source):
        """Copies a file to the output, and returns its name."""
        directory = "%s/%s" % (self.output, directory)
        os.makedirs(directory, exist_ok=True)
        name = str(len(os.listdir(directory)))
        shutil.copyfile(source, "%s/%s" % (directory, name))
        os.chmod("%s/%s" % (directory, name), 0o755 if os.access(source, os.X_OK) else 0o644)
        return name

    def execute(self):
        root = images.compose(self, os.path.abspath("result"))
        image = {"directories": [], "files": {}, "indexes": {}, "links": {}}
        for directory, names, others in os.walk(root):
            relative = os.path.relpath(directory, root)
            relative = "" if relative == "." else relative + "/"
            for name in sorted(names + others):
                path, full = relative + name, "%s/%s" % (directory, name)
                if os.path.islink(full):
                    image["links"][path] = os.readlink(full)
                elif os.path.isdir(full):
                    image["directories"].append(path)
                    if "/" + path in self.by_output:
                        image["indexes"][path] = {"index": self.by_output["/" + path], "path": "/" + path}
                else:
                    image["files"][path] = self.describe_file(full)
        image["directories"].sort()
        # Only those of which there is output are of use.
        used = sorted({file["index"] for f in ("files", "indexes") for file in image[f].values() if "index" in file})
        for name in "files", "indexes":
            for file in image[name].values():
                if "index" in file:
                    file["index"] = used.index(file["index"])
        for name, value in ("image", image), ("indexes", [self.indexes[number] for number in used]):
            build_element.write("%s/%s.json" % (self.output, name), json.dumps(value, indent=0, sort_keys=True))
        shutil.rmtree(self.tmp, ignore_errors=True)

    def describe_file(self, full):
        origin = self.origin(full)
        if origin:
            return {"element": origin[0], "path": origin[1]}
        written = self.written(full)
        if not written:
            return {"created": self.store("created", full)}
        if written not in self.by_output:
            raise Unsupported("There is no telling what created " + written)
        return {"index": self.by_output[written], "path": written}


def main():
    options, rootfs, output, *artifacts = sys.argv[1:]
    with open(options, encoding="utf-8") as f:
        options = json.load(f)
    os.umask(0o022)
    output = os.path.abspath(output)
    os.makedirs(output)
    with build_element.limited_output():
        try:
            partial_build.execute(DryIntegration(options, os.path.abspath(rootfs), output, interfaces.load_all(artifacts)))
        except Unsupported as reason:
            shutil.rmtree(output)
            os.makedirs(output)
            build_element.write(output + "/unsupported.json", json.dumps(str(reason)))


if __name__ == "__main__":
    main()
