#!/bin/bash
# run_bonanza.sh DIRECTORY: creates a workspace that has the experiment, for Bonanza. It
# always uses groups. FLEX is a directory with the sources of flex. This doesn't build it:
#
#     bonanza_bazel build //:prog //:ordinary
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
directory=$(mkdir -p "$1" && cd "$1" && pwd)
[ -z "$(ls -A "$directory")" ] || { echo "$directory is not empty" >&2; exit 1; }
cp "$root/REPO.bazel" "$directory" 2> /dev/null || true
cp -r "$root/bonanza/patches" "$root/bonanza/rootfs" "$directory"
touch "$directory/patches/BUILD.bazel"
cp -r "$here"/{element.bzl,element.py,in_rootfs.sh,ordinary.c,gen,prog} "$directory"
cp -r "$FLEX" "$directory/flex"
(cd "$root" && CGO_ENABLED=0 go build -o "$directory/stand-in" ./cmd/compiler-stand-in)
grep -v '^ *#' "$root/bonanza/.bazelrc" > "$directory/.bazelrc"
sed 's|^load("@//:|load("//:|' "$here/flex.BUILD" > "$directory/flex/BUILD.bazel"
sed -e 's|"@flex"|"//flex"|' -e 's|srcs = \["element.py"\]|srcs = ["in_rootfs.sh"]|' \
    -e '/name = "runtime"/a\    srcs = ["element.py", "@ubuntu_rootfs//:rootfs"],' \
    -e 's|build_setting_default = 0|build_setting_default = 8|' "$here/experiment.BUILD" > "$directory/BUILD.bazel"
{
    # The platform of the workers, and the versions and patches that Bonanza needs.
    echo
    sed -n '/^platform(/,/^)/p' "$root/bonanza/BUILD.bazel" | grep -v visibility
} >> "$directory/BUILD.bazel"
{
    cat << EOF
module(name = "conversions_as_actions")

bazel_dep(name = "bonanza_rootfs")
bazel_dep(name = "platforms", version = "1.1.0")
bazel_dep(name = "rules_cc", version = "0.2.22")
EOF
    grep -E '^bazel_dep.*"(protobuf|rules_python|rules_rust)"' "$root/bonanza/MODULE.bazel" || true
    cat << EOF
local_path_override(module_name = "bonanza_rootfs", path = "rootfs")

rootfs = use_extension("@bonanza_rootfs//:extensions.bzl", "rootfs")
use_repo(rootfs, "ubuntu_rootfs")

register_execution_platforms("//:worker")
EOF
    # Those of modules that this doesn't need itself, but toolchains do.
    sed -n '/^single_version_override(/,/^)/p' "$root/bonanza/MODULE.bazel"
} > "$directory/MODULE.bazel"
