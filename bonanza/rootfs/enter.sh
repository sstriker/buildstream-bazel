#!/bin/sh
# Run a command inside of the rootfs:
#
#     enter.sh <command> [args...]
#
# The current directory and any paths in BIND are visible to it. BIND has the
# form "<path>[:<path inside of the rootfs>] ...".
#
# The workers do not permit unprivileged user namespaces, so proot is used: it
# redirects the paths in system calls using ptrace, and needs no privileges.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
binds="-b $(pwd)"
for b in ${BIND:-}; do
    binds="$binds -b $b"
done
# A private /tmp: actions of other builds share the one of the worker.
tmp=$(mktemp -d)
status=0
# shellcheck disable=SC2086 # split on spaces
env -i \
    PATH="${ROOTFS_PATH:-/usr/bin:/usr/sbin}" HOME=/root LC_ALL=C.UTF-8 TMPDIR=/tmp \
    PROOT_TMP_DIR="$tmp" ${ROOTFS_ENV:-} \
    "$here/proot" -r "$here/root" -b /proc -b /dev -b "$tmp:/tmp" $binds \
    -w "$(pwd)" "$@" || status=$?
rm -rf "$tmp"
exit $status
