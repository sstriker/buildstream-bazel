#!/usr/bin/env python3
"""Assemble the rootfs described by a lockfile written by lock_rootfs.py.

Runs on a Bonanza worker as part of the `ubuntu_rootfs` repository rule, so it
may only use what the worker's base system provides: python3 and dpkg-deb.

Packages are unpacked without running their maintainer scripts. The few effects
of those scripts that builds depend on are reproduced by finish().
"""
import argparse
import concurrent.futures
import fnmatch
import hashlib
import os
import shutil
import subprocess
import tarfile
import tempfile
import time
import urllib.request

# Never read by a build, but responsible for most of the files.
PRUNE = [
    "usr/share/doc", "usr/share/man", "usr/share/info", "usr/share/locale",
    "usr/share/lintian", "usr/share/bug", "usr/share/doc-base", "usr/share/gtk-doc",
    "usr/share/icons", "usr/share/bash-completion", "usr/share/zsh", "usr/share/fish",
    "usr/share/zoneinfo", "usr/share/ca-certificates", "usr/lib/systemd",
    "usr/lib/udev", "usr/bin/X11",
    "var", "boot", "home", "media", "mnt", "opt", "srv", "run",
    "etc/ssl/certs", "etc/systemd", "etc/init.d", "etc/cron.daily", "etc/apt",
]

# Large files that no conversion or build of the corpus uses. The actions of
# repository rules get a writable copy of all files in every directory that they
# access, and those copies count towards the worker's limit on the size of files
# written by an action (maximumFilePoolSizeBytes, 1 GB by default).
PRUNE_FILES = [
    "usr/bin/*lto-dump*",
    "usr/lib/gcc/*/lib?san.a", "usr/lib/gcc/*/libhwasan.a",
    "usr/lib/x86_64-linux-gnu/lib?san.so.*", "usr/lib/x86_64-linux-gnu/libhwasan.so.*",
    # Drivers of Mesa: only its headers and the libraries that load them matter.
    "usr/lib/x86_64-linux-gnu/libLLVM*", "usr/lib/x86_64-linux-gnu/libgallium-*",
]

# Normally created by update-alternatives in maintainer scripts.
ALTERNATIVES = {
    "usr/bin/awk": "gawk",
    "usr/bin/cc": "gcc",
    "usr/bin/c++": "g++",
    "usr/bin/c89": "c89-gcc",
    "usr/bin/c99": "c99-gcc",
    "usr/bin/f77": "gfortran",
    "usr/bin/f95": "gfortran",
    "usr/bin/yacc": "bison.yacc",
    "usr/bin/lex": "flex",
}


def fetch(url, sha256, out):
    for attempt in range(5):
        try:
            with urllib.request.urlopen(url, timeout=60) as r:
                data = r.read()
            break
        except OSError:
            if attempt == 4:
                raise
            time.sleep(2 ** attempt)
    got = hashlib.sha256(data).hexdigest()
    if got != sha256:
        raise SystemExit(f"{url}: SHA-256 is {got}, want {sha256}")
    with open(out, "wb") as f:
        f.write(data)
    return out


def unpack(deb, root):
    """Unpack a .deb into root, without ever placing anything outside of it.

    Absolute symbolic links are relative to the root of the installed system,
    so they are rewritten to relative ones. Links that leave the root are
    refused, both as members and as parents of other members.
    """
    def resolve(name):
        path = os.path.normpath(name)
        if path.startswith(("/", "..")):
            raise SystemExit(f"{deb}: member {name!r} is located outside of the package")
        parent = os.path.realpath(os.path.join(root, os.path.dirname(path)))
        if parent != root and not parent.startswith(root + "/"):
            raise SystemExit(f"{deb}: member {name!r} is located outside of the rootfs")
        return parent, os.path.join(parent, os.path.basename(path))

    fsys = subprocess.Popen(["dpkg-deb", "--fsys-tarfile", deb], stdout=subprocess.PIPE)
    with tarfile.open(fileobj=fsys.stdout, mode="r|") as tar:
        for member in tar:
            name = os.path.normpath(member.name)
            if name == "." or any(name == p or name.startswith(p + "/") for p in PRUNE):
                continue
            if any(fnmatch.fnmatchcase(name, p) for p in PRUNE_FILES):
                continue
            parent, path = resolve(name)
            os.makedirs(parent, exist_ok=True)
            if member.isdir():
                # Keep links to directories, such as /bin -> usr/bin.
                os.makedirs(path, exist_ok=True)
                continue
            if os.path.lexists(path):
                os.unlink(path)
            if member.issym():
                if member.linkname.startswith("/"):
                    target = root + os.path.normpath(member.linkname)
                else:
                    target = os.path.normpath(os.path.join(parent, member.linkname))
                if target != root and not target.startswith(root + "/"):
                    raise SystemExit(f"{deb}: link {name!r} leads outside of the rootfs")
                os.symlink(os.path.relpath(target, parent), path)
            elif member.islnk():
                os.link(resolve(member.linkname)[1], path)
            elif member.isreg():
                with open(path, "wb") as f:
                    shutil.copyfileobj(tar.extractfile(member), f)
                # Setuid bits are meaningless here, and every file has to be
                # readable by whoever runs the build.
                os.chmod(path, 0o755 if member.mode & 0o111 else 0o644)
    if fsys.wait() != 0:
        raise SystemExit(f"dpkg-deb failed on {deb}")


def finish(root):
    for path, target in ALTERNATIVES.items():
        p = os.path.join(root, path)
        if not os.path.lexists(p) and os.path.lexists(os.path.join(os.path.dirname(p), target)):
            os.symlink(target, p)
    for d in ("proc", "sys", "dev", "tmp", "root", "run", "var/tmp", "etc/ssl/certs"):
        os.makedirs(os.path.join(root, d), exist_ok=True)
    # The worker's CA bundle suffices for the rare configure step that
    # downloads something.
    ca = "/etc/ssl/certs/ca-certificates.crt"
    if os.path.exists(ca):
        shutil.copyfile(ca, os.path.join(root, ca[1:]))
    with open(os.path.join(root, "etc/passwd"), "w") as f:
        f.write("root:x:0:0:root:/root:/bin/sh\nnobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n")
    with open(os.path.join(root, "etc/group"), "w") as f:
        f.write("root:x:0:\nnogroup:x:65534:\n")
    # Drop links into pruned directories and to files that maintainer scripts
    # would have created. Let the others point to their final target: Bonanza
    # used to crash on links to links in directories that are action inputs
    # (fixed by "Don't crash if symlinks point to symlinks in unloaded
    # directories").
    for directory, dirs, files in os.walk(root):
        for name in dirs + files:
            p = os.path.join(directory, name)
            if os.path.islink(p):
                target = os.path.relpath(os.path.realpath(p), directory)
                exists = os.path.exists(p)
                os.unlink(p)
                if exists:
                    os.symlink(target, p)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("lock")
    ap.add_argument("root")
    ap.add_argument("--mirror", default="https://snapshot.ubuntu.com/ubuntu")
    args = ap.parse_args()

    debs, snapshot = [], None
    with open(args.lock) as f:
        for line in f:
            fields = line.split()
            if not fields or line.startswith("#"):
                continue
            if fields[0] == "snapshot":
                snapshot = fields[1]
            else:
                debs.append((fields[0], fields[1]))
    # base-files provides the /bin -> usr/bin links that the paths inside of
    # other packages are resolved through.
    debs.sort(key=lambda d: (not os.path.basename(d[1]).startswith("base-files_"), d[1]))

    os.makedirs(args.root)
    root = os.path.realpath(args.root)
    with tempfile.TemporaryDirectory() as tmp, concurrent.futures.ThreadPoolExecutor(16) as pool:
        futures = [
            pool.submit(fetch, f"{args.mirror}/{snapshot}/{path}", sha256, os.path.join(tmp, sha256))
            for sha256, path in debs
        ]
        for future in futures:
            deb = future.result()
            unpack(deb, root)
            os.unlink(deb)
    finish(root)


if __name__ == "__main__":
    main()
