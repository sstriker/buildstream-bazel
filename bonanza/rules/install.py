"""Builds a CMake project and installs it: install.py <src> <prefix> <destination> [K=V...]"""

import os
import shutil
import subprocess
import sys

src, prefix, destination, *defines = sys.argv[1:]
build = "/tmp/build"
staging = "/tmp/staging"
for command in (
    ["cmake", "-S", src, "-B", build, "-G", "Ninja", "-DCMAKE_BUILD_TYPE=Release",
     "-DBUILD_SHARED_LIBS=OFF", "-DCMAKE_INSTALL_LIBDIR=lib",
     "-DCMAKE_INSTALL_PREFIX=" + destination] + ["-D" + d for d in defines],
    ["cmake", "--build", build],
    ["cmake", "--install", build],
):
    done = subprocess.run(command, env=dict(os.environ, DESTDIR=staging),
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if done.returncode:
        sys.stderr.write(done.stdout[-8000:].decode(errors="replace"))
        sys.exit(done.returncode)
shutil.move(staging + destination, prefix)
