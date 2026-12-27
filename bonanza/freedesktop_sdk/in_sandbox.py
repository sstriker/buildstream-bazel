"""Runs a command of an action in the sandbox of an element.

    in_sandbox.py <sandbox.json> <execution root> <directory> <rootfs> <command> [args...]

Programs that generate code need what the element depends on where that gets
installed, like build systems do. The command sees the execution root at its own
path in addition, so that any path that Bazel passes remains valid.

The JSON file has the "layout" of the element, in the format of resolve.py, the
paths of its "artifacts", and the "environment".
"""

import ctypes
import json
import os
import re
import subprocess
import sys
import tempfile

import build_element
import namespaces

# What takes long to stage, while it is not what programs read.
UNUSED = re.compile(r"usr/(lib/debug|share/(doc|gtk-doc|help|info|locale|man))(/.*)?")


def stage(spec, execution_root):
    # Files of the inputs can only be linked to from the file system that these are in.
    tree = build_element.Tree(tempfile.mkdtemp(prefix=".sandbox-", dir=execution_root))
    for location, names in spec["layout"]:
        for name in names:
            build_element.Artifact(os.path.join(execution_root, spec["artifacts"][name])).stage(
                tree, location, lambda path: not UNUSED.fullmatch(path))
    return tree


def main():
    spec, execution_root, directory, rootfs, *command = sys.argv[1:]
    with open(spec, encoding="utf-8") as f:
        spec = json.load(f)
    tree = stage(spec, execution_root)
    temporary = tempfile.mkdtemp(prefix="sandbox-")
    # What Bazel sets is specific to the action, except for the programs to use.
    inherited = {k: v for k, v in os.environ.items() if k not in ("PATH", "PYTHONHOME", "PYTHONPATH", "TMPDIR")}
    environment = spec["environment"] | inherited
    binds = {"/proc": "/proc", "/dev": "/dev", temporary: "/tmp", execution_root: execution_root}
    for target in binds.values():
        resolved = "/" + tree.directory(target)
        if resolved != target:
            sys.exit("%s is a symbolic link in the sandbox" % target)
    if namespaces.available():
        libc = ctypes.CDLL(None, use_errno=True)
        sys.exit(subprocess.run(
            command, env=environment, check=False,
            preexec_fn=lambda: namespaces.enter(libc, tree.root, binds, directory)).returncode)
    arguments = [os.path.join(rootfs, "proot"), "-0", "-r", tree.root, "-w", directory]
    for source, target in binds.items():
        arguments += ["-b", "%s:%s" % (source, target)]
    sys.exit(subprocess.run(arguments + command, env=environment | {"PROOT_TMP_DIR": temporary}, check=False).returncode)


if __name__ == "__main__":
    main()
