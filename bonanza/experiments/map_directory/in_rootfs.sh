#!/bin/sh
# Runs element.py in the rootfs, as the workers of Bonanza have no namespaces.
mnt=$(mktemp -d)
status=0
BIND="$mnt:/mnt" ROOTFS_ENV="IN_ROOTFS=1" external/*ubuntu_rootfs/enter.sh \
    /usr/bin/python3 "$(dirname "$0")/element.py" "$@" || status=$?
rm -rf "$mnt"
exit $status
