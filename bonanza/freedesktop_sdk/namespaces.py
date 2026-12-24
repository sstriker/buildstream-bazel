"""Runs commands in another root directory, using unprivileged user namespaces.

Not all workers permit these. Ubuntu, for one, needs the sysctl
kernel.apparmor_restrict_unprivileged_userns to be 0. The alternative, proot,
traces all system calls that involve paths, which makes builds a lot slower.
"""

import ctypes
import functools
import os
import subprocess
import sys

MS_BIND, MS_REC, MS_PRIVATE = 0x1000, 0x4000, 0x40000


def mount(libc, source, target, flags):
    if libc.mount(os.fsencode(source), os.fsencode(target), None, flags, None):
        number = ctypes.get_errno()
        raise OSError(number, os.strerror(number), target)


def enter(libc, root, binds, directory):
    """Makes a directory the root of this process, which becomes the root user."""
    uid, gid = os.geteuid(), os.getegid()
    os.unshare(os.CLONE_NEWUSER | os.CLONE_NEWNS)
    for name, content in (("setgroups", "deny"), ("uid_map", "0 %d 1" % uid), ("gid_map", "0 %d 1" % gid)):
        with open("/proc/self/" + name, "w") as f:
            f.write(content)
    mount(libc, "none", "/", MS_REC | MS_PRIVATE)
    for source, target in binds.items():
        mount(libc, source, root + target, MS_BIND | MS_REC)
    os.chroot(root)
    os.chdir(directory)


@functools.cache
def available():
    """Whether the worker permits all of the above."""
    child = os.fork()
    if child == 0:
        try:
            enter(ctypes.CDLL(None, use_errno=True), "/", {}, "/")
            os._exit(0)
        except BaseException:
            os._exit(1)
    return os.waitpid(child, 0)[1] == 0


def run(root, binds, directory, command, environment):
    """Runs a command, and returns its exit code."""
    libc = ctypes.CDLL(None, use_errno=True)
    created = []
    for target in binds.values():
        if not os.path.isdir(root + target):
            os.mkdir(root + target)
            created.append(root + target)
    try:
        return subprocess.run(
            command, env=environment, stdin=subprocess.DEVNULL, stdout=sys.stderr,
            preexec_fn=lambda: enter(libc, root, binds, directory)).returncode
    finally:
        # Mount points are not part of what gets built.
        for path in created:
            os.rmdir(path)
