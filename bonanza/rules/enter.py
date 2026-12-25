"""Runs a command inside of the rootfs: enter.py <namespaces.py> <rootfs> <command> [args...]

This does the same as enter.sh of the rootfs, using the same variables. That
runs proot, which intercepts system calls with ptrace, just like build-tracer.
Using both makes builds many times slower. So use namespaces on workers that
permit them, and only leave it to enter.sh on others.
"""

import ctypes
import os
import shutil
import subprocess
import sys
import tempfile


def exists_below(source, targets):
    return all(os.path.exists(os.path.join(source, *target)) for target in targets)


def populate(source, root, path, targets, binds):
    """Fills a directory with mount points for what the rootfs has there.

    The rootfs is read-only. If it lacks a target, which is a path relative to
    this directory, mount what is next to it one by one.
    """
    names = set(os.listdir(source)) if os.path.isdir(source) else set()
    for name in sorted(names.union(t[0] for t in targets)):
        original, target = os.path.join(source, name), "%s/%s" % (path, name)
        below = [t[1:] for t in targets if t[0] == name and len(t) > 1]
        if below and not exists_below(original, below):
            os.mkdir(root + target)
            populate(original, root, target, below, binds)
        elif os.path.islink(original):
            os.symlink(os.readlink(original), root + target)
        elif name in names:
            create(original, root + target)
            binds[target] = original


def create(like, path):
    """Creates something to mount a file or directory on, unless it's there already."""
    if os.path.isdir(like):
        os.makedirs(path, exist_ok=True)
    elif not os.path.exists(path):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w"):
            pass


def main():
    _, namespaces_path, rootfs, *command = sys.argv
    sys.path.insert(0, os.path.dirname(namespaces_path))
    import namespaces

    if not namespaces.available():
        os.environ.pop("PYTHONHOME", None)
        enter = os.path.join(rootfs, "enter.sh")
        os.execv(enter, [enter] + command)

    # Not in /tmp of the rootfs, which is private as well.
    scratch = tempfile.mkdtemp()
    root, tmp = scratch + "/root", scratch + "/tmp"
    os.mkdir(root)
    os.mkdir(tmp)
    extra = {os.getcwd(): os.getcwd()}
    for bind in os.environ.get("BIND", "").split():
        source, _, target = bind.partition(":")
        extra[target or source] = source
    inside, outside = {}, {}
    for target, source in extra.items():
        (inside if target.startswith("/tmp/") else outside)[target] = source
    binds = {}
    targets = [tuple(t.strip("/").split("/")) for t in ["/dev", "/proc", "/tmp", *outside]]
    populate(os.path.join(rootfs, "root"), root, "", targets, binds)
    for target, source in {"/dev": "/dev", "/proc": "/proc", "/tmp": tmp, **outside}.items():
        # Otherwise there is something to mount it on already.
        parent = os.path.dirname(target)
        if not any(parent == b or parent.startswith(b + "/") for b in binds):
            create(source, root + target)
        binds.pop(target, None)
        binds[target] = source
    for target, source in inside.items():
        create(source, scratch + target)
        binds[target] = source

    libc = ctypes.CDLL(None, use_errno=True)
    directory = os.getcwd()
    environment = {
        "HOME": "/root",
        "LC_ALL": "C.UTF-8",
        "PATH": os.environ.get("ROOTFS_PATH", "/usr/bin:/usr/sbin"),
        "TMPDIR": "/tmp",
    }
    status = subprocess.run(
        command, env=environment,
        preexec_fn=lambda: namespaces.enter(libc, root, {s: t for t, s in binds.items()}, directory)).returncode
    shutil.rmtree(scratch, ignore_errors=True)
    sys.exit(status if status >= 0 else 128 - status)


if __name__ == "__main__":
    main()
