"""Runs proot: proot.py <proot> [args...]

proot 5.3.0, the last release that has binaries, does not know about system
calls that Linux gained since. Paths that are passed to those refer to the
worker instead of the rootfs, so that "[ -x file ]" fails for any file. This
makes the kernel claim to lack these calls. Programs then use older ones.
"""

import ctypes
import os
import struct
import sys

ENOSYS = 38
AUDIT_ARCH_X86_64 = 0xC000003E
CALLS = {
    "openat2": 437,
    "faccessat2": 439,
    "fchmodat2": 452,
}

PR_SET_SECCOMP = 22
PR_SET_NO_NEW_PRIVS = 38
SECCOMP_MODE_FILTER = 2
SECCOMP_RET_ERRNO = 0x00050000
SECCOMP_RET_ALLOW = 0x7FFF0000
LOAD, JUMP_IF_EQUAL, RETURN = 0x20, 0x15, 0x06


class Program(ctypes.Structure):
    _fields_ = [("length", ctypes.c_ushort), ("filter", ctypes.c_char_p)]


def install_filter():
    """Applies to this process and, as proot can't undo it, all below it."""
    def instruction(code, value, if_true=0, if_false=0):
        return struct.pack("=HBBI", code, if_true, if_false, value)

    calls = list(CALLS.values())
    instructions = [
        instruction(LOAD, 4),  # seccomp_data.arch
        instruction(JUMP_IF_EQUAL, AUDIT_ARCH_X86_64, 0, len(calls) + 1),
        instruction(LOAD, 0),  # seccomp_data.nr
    ]
    for i, call in enumerate(calls):
        instructions.append(instruction(JUMP_IF_EQUAL, call, len(calls) - i))
    instructions += [
        instruction(RETURN, SECCOMP_RET_ALLOW),
        instruction(RETURN, SECCOMP_RET_ERRNO | ENOSYS),
    ]
    program = Program(len(instructions), b"".join(instructions))
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) or \
            libc.prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, ctypes.byref(program), 0, 0):
        sys.exit("Failed to install a seccomp filter: " + os.strerror(ctypes.get_errno()))


if __name__ == "__main__":
    install_filter()
    # Set by the proot script for this interpreter only.
    os.environ.pop("PYTHONHOME", None)
    os.execv(sys.argv[1], sys.argv[1:])
