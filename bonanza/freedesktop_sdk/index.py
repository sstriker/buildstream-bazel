"""Runs integration commands that create an index, as an action.

    index.py <index.json> <output>
    index.py --compare <image.json> <artifact> <output> [<index>...]

The sandbox only has the programs, and what these read. The first argument is an entry
of indexes.json, which integration.py describes, with in addition "artifacts", the paths
of its elements, "inputs", the directory with its files, and "rootfs". The output is an
artifact with only what the commands are supposed to write.

The second form compares an image that has the output of all actions to the one that
running all commands results in. What it writes is a JSON object with a reason for each
path that differs. It doesn't compare what elements install.
"""

import contextlib
import json
import os
import re
import shlex
import shutil
import sys
import tempfile

import build_element
import interfaces


def load(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


class Index(build_element.Build):
    def place(self, path, source):
        """Puts a file in the sandbox."""
        full = self.stage.replace(path)
        if not full:
            sys.exit("There is a directory in place of " + path)
        shutil.copyfile(source, full)
        os.chmod(full, 0o755 if os.access(source, os.X_OK) else 0o644)

    def remove_others(self):
        """Removes what commands would read, but isn't listed. An image may lack files of an element."""
        spec, root = self.spec, self.stage.root
        for pattern in spec["reads"]:
            components = pattern.strip("/").split("/")
            fixed = next((i for i, c in enumerate(components) if set(c) & set("*?[")), len(components) - 1)
            directory = interfaces.follow(root, "/".join(components[:fixed]))
            expression = re.compile(build_element.glob_to_regex(
                "/".join([*filter(None, [directory]), *components[fixed:]])))
            for current, names, files in os.walk("%s/%s" % (root, directory)):
                for name in names + files:
                    full = "%s/%s" % (current, name)
                    path = os.path.relpath(full, root)
                    if (os.path.islink(full) or os.path.isfile(full)) and expression.fullmatch(path):
                        if "/" + path not in spec["files"] and "/" + path not in spec["links"]:
                            os.unlink(full)
        self.stage.resolved = {"": ""}

    def stage_dependencies(self):
        super().stage_dependencies()
        self.remove_others()
        spec = self.spec
        # Of these paths, only the last component can be a symlink.
        for path, target in sorted(spec["links"].items()):
            full = self.stage.locate(path)
            if not os.path.islink(full):
                full = self.stage.replace(path)
                if not full:
                    sys.exit("There is a directory in place of the symlink " + path)
                os.symlink(target, full)
        self.stage.resolved = {"": ""}
        for path in spec["directories"]:
            self.stage.directory(path)
        for path, file in spec["files"].items():
            self.place(path, "%s/%s" % (spec["inputs"], file["input"]) if "input" in file else "%s/files/%s" % (
                self.artifacts[file["element"]].path, file["path"]))
        # Some store these. In an image that OSTree deploys, all are 0.
        for path in [*spec["files"], *spec["directories"][::-1]]:
            os.utime("%s/%s" % (self.stage.root, path), (0, 0))

    def execute(self):
        self.stage_dependencies()
        for path in ("/proc", "/dev", "/tmp"):
            self.stage.directory(path)
        for path in self.spec["outputs"]:
            self.stage.directory(os.path.dirname(path))
        for command in self.spec["commands"]:
            self.stage.directory(command["cwd"])
            self.run(shlex.join(command["argv"]), command["environment"], command["cwd"])
        self.stage.resolved = {"": ""}
        result = build_element.Tree(os.path.abspath("result"))
        for path in self.spec["outputs"]:
            source = self.stage.locate(path)
            if not os.path.lexists(source):
                sys.exit("The commands don't create " + path)
            os.rename(source, result.replace(path))
        self.collect(result.root)
        build_element.write(self.output + "/public.json", "{}")
        shutil.rmtree(self.tmp, ignore_errors=True)


def create(spec, output):
    root, spec = os.getcwd(), load(spec)
    output = os.path.abspath(output)
    os.makedirs(output, exist_ok=True)
    spec["inputs"] = os.path.abspath(spec["inputs"])
    artifacts = {name: build_element.Artifact(os.path.abspath(path)) for name, path in spec["artifacts"].items()}
    # Files can only be linked to from the file system that these are in.
    directory = tempfile.mkdtemp(prefix=".index-", dir=root)
    with build_element.limited_output(), contextlib.chdir(directory):
        Index(
            spec | {"layout": [["/", spec["elements"]]]}, None, None, os.path.abspath("%s/%s" % (root, spec["rootfs"])),
            output, artifacts).execute()
    shutil.rmtree(directory, ignore_errors=True)


def contents(path):
    with open(path, "rb") as f:
        return f.read()


def differences(image, artifact, indexes):
    created, image = os.path.dirname(image) + "/created", load(image)
    artifact = build_element.Artifact(artifact)
    indexes = [build_element.Artifact(path) for path in indexes]
    files, links, directories = dict(image["files"]), dict(image["links"]), set(image["directories"])
    # Commands ran in a directory that the elements had, or created these.
    for path, index in image["indexes"].items():
        source, prefix = indexes[index["index"]], index["path"].strip("/") + "/"
        files |= {
            path + "/" + p.removeprefix(prefix): {"index": index["index"], "path": p}
            for p in source.files() if p.startswith(prefix)}
        links |= {path + "/" + p.removeprefix(prefix): t for p, t in source.links.items() if p.startswith(prefix)}
        directories |= {path + "/" + p.removeprefix(prefix) for p in source.directories if p.startswith(prefix)}
    result, expected = {}, set(artifact.files())
    for found, others, kind in (
            (files.keys(), expected, "file"), (links.keys(), artifact.links.keys(), "symlink"),
            (directories, set(artifact.directories), "directory")):
        result |= {path: "missing " + kind for path in others - found} | {path: "extra " + kind for path in found - others}
    result |= {p: "target of symlink" for p in links.keys() & artifact.links.keys() if links[p] != artifact.links[p]}
    for path in files.keys() & expected:
        file, full = files[path], "%s/files/%s" % (artifact.path, path)
        if "created" in file:
            if contents("%s/%s" % (created, file["created"])) != contents(full):
                result[path] = "contents, by a command"
        elif "index" in file:
            if contents("%s/files/%s" % (indexes[file["index"]].path, file["path"].strip("/"))) != contents(full):
                result[path] = "contents, by an action"
    return result


def main():
    os.umask(0o022)
    if sys.argv[1] == "--compare":
        image, artifact, output, *indexes = sys.argv[2:]
        build_element.write(output, json.dumps(differences(image, artifact, indexes), indent=0, sort_keys=True))
    else:
        create(*sys.argv[1:])


if __name__ == "__main__":
    main()
