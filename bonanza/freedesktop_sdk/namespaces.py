"""Runs commands in another root directory, using unprivileged user namespaces.

Not all workers permit these. Ubuntu, for one, needs the sysctl
kernel.apparmor_restrict_unprivileged_userns to be 0. The alternative, proot,
traces all system calls that involve paths, which makes builds a lot slower.
"""

import ctypes
import functools
import os
import socket
import struct
import subprocess
import sys

MS_BIND, MS_REC, MS_PRIVATE = 0x1000, 0x4000, 0x40000

PR_SET_SECCOMP, SECCOMP_MODE_FILTER = 22, 2
SECCOMP_RET_ALLOW, SECCOMP_RET_ERRNO = 0x7fff0000, 0x00050000
BPF_LOAD, BPF_JUMP_IF_EQUAL, BPF_RETURN = 0x20, 0x15, 0x06
CHOWN_SYSTEM_CALLS = {
    # AUDIT_ARCH_X86_64: chown, fchown, lchown, fchownat
    0xc000003e: [92, 93, 94, 260],
    # AUDIT_ARCH_I386: the same, of which three have variants for 16-bit IDs
    0x40000003: [212, 207, 198, 298, 182, 95, 16],
}


def mount(libc, source, target, flags):
    if libc.mount(os.fsencode(source), os.fsencode(target), None, flags, None):
        number = ctypes.get_errno()
        raise OSError(number, os.strerror(number), target)


def ignore_chown(libc):
    """Makes changing the owner of files a successful no-op, like proot does.

    Programs like tar do so if they run as root. The file system that workers
    run actions in refuses it, even if the owner remains the same.
    """
    program = []
    for architecture, calls in CHOWN_SYSTEM_CALLS.items():
        program += [
            (BPF_LOAD, 0, 0, 4),  # seccomp_data.arch
            (BPF_JUMP_IF_EQUAL, 0, len(calls) + 3, architecture),
            (BPF_LOAD, 0, 0, 0),  # seccomp_data.nr
        ]
        program += [(BPF_JUMP_IF_EQUAL, len(calls) - i, 0, call) for i, call in enumerate(calls)]
        program += [(BPF_RETURN, 0, 0, SECCOMP_RET_ALLOW), (BPF_RETURN, 0, 0, SECCOMP_RET_ERRNO)]
    program.append((BPF_RETURN, 0, 0, SECCOMP_RET_ALLOW))
    instructions = ctypes.create_string_buffer(b"".join(struct.pack("=HBBI", *i) for i in program))
    header = ctypes.create_string_buffer(struct.pack("@HP", len(program), ctypes.addressof(instructions)))
    if libc.prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, header, 0, 0):
        number = ctypes.get_errno()
        raise OSError(number, os.strerror(number))


def enter(libc, root, binds, directory):
    """Makes a directory the root of this process, which becomes the root user."""
    uid, gid = os.geteuid(), os.getegid()
    os.unshare(os.CLONE_NEWUSER | os.CLONE_NEWNS | os.CLONE_NEWUTS)
    for name, content in (("setgroups", "deny"), ("uid_map", "0 %d 1" % uid), ("gid_map", "0 %d 1" % gid)):
        with open("/proc/self/" + name, "w") as f:
            f.write(content)
    # Some elements, such as CMake, store the name in what they install.
    socket.sethostname("localhost")
    mount(libc, "none", "/", MS_REC | MS_PRIVATE)
    for source, target in binds.items():
        mount(libc, source, root + target, MS_BIND | MS_REC)
    os.chroot(root)
    os.chdir(directory)
    ignore_chown(libc)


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
