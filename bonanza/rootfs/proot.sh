#!/bin/sh
# Run proot with the filter of proot.py, using the Python in the rootfs.
here=${0%/*}
lib="$here/root/usr/lib/x86_64-linux-gnu"
PYTHONHOME="$here/root/usr" exec "$lib/ld-linux-x86-64.so.2" --library-path "$lib" \
    "$here/root/usr/bin/python3.12" -B -S "$here/proot.py" "$here/proot.bin" "$@"
