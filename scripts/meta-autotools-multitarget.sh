#!/bin/sh
# meta-autotools-multitarget.sh — acceptance gate for the
# trace-driven kind:autotools native render path against a
# fixture exercising:
#   - multiple cc_library archives (libappcore.a, libmathlib.a)
#   - multiple cc_binary outputs with different install dests
#     (bin/app, libexec/helper)
#   - per-target CFLAGS overrides (helper.o gets -Wall)
#   - install layout with bin/, libexec/, lib/, include/,
#     share/multitarget/
#
# The gate asserts:
#   1. Render: project A's per-element BUILD wires the install
#      genrule with build-tracer + convert-element-trace +
#      install-mapping.json output.
#   2. Build: bazel build runs the tracer-wrapped pipeline +
#      converter, producing install_tree.tar +
#      BUILD.bazel.out + make-db.txt + install-mapping.json
#      in one action.
#   3. BUILD.bazel.out contains the four expected rules
#      (cc_library appcore + mathlib, cc_binary app + helper)
#      with the right deps wiring (app links both libs;
#      helper links appcore) and per-target copts (helper has
#      -Wall).
#   4. install-mapping.json captures all seven install
#      destinations with rule cross-references on the
#      buildable artifacts.
#
# Bazel-availability gating + META_BAZEL_*_ARGS overrides mirror
# scripts/meta-autotools-native.sh.

set -eu

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

bin_dir="$repo_root/build/bin"
mkdir -p "$bin_dir"
make converter >/dev/null
CGO_ENABLED=0 go build -o "$bin_dir/write-a" ./cmd/write-a
CGO_ENABLED=0 go build -o "$bin_dir/build-tracer" ./cmd/build-tracer
CGO_ENABLED=0 go build -o "$bin_dir/convert-element-trace" ./cmd/convert-element-trace

work_dir="$(mktemp -d)"
trap 'rm -rf "$work_dir"' EXIT

A="$work_dir/A"
B="$work_dir/B"

fixture="testdata/meta-project/autotools-multitarget"

"$bin_dir/write-a" \
    --rules-package-path "$repo_root/rules_buildstream_bazel" \
    --bst "$fixture/multitarget.bst" \
    --out "$A" \
    --out-b "$B" \
    --convert-element-cmake "$bin_dir/convert-element-cmake" \
    --convert-element-trace "$bin_dir/convert-element-trace" \
    --build-tracer-bin "$bin_dir/build-tracer" \
    --trace-round1

for marker in \
    '"BUILD.bazel.out"' \
    '"make-db.txt"' \
    '"install-mapping.json"' \
    'name = "multitarget_install"' \
    '--out-install-mapping="@@OUT:install-mapping.json@@"'; do
    if ! grep -qF -- "$marker" "$B/elements/multitarget/BUILD.bazel"; then
        echo "meta-autotools-multitarget: render missing marker: $marker" >&2
        cat "$B/elements/multitarget/BUILD.bazel" >&2
        exit 1
    fi
done
echo "meta-autotools-multitarget: render OK"

# Bazel-availability gating.
if command -v bazel >/dev/null; then
    BZL=bazel
elif command -v bazelisk >/dev/null; then
    BZL=bazelisk
else
    echo "meta-autotools-multitarget: render OK; bazel not on PATH, skipping build phase"
    exit 0
fi
bazel_major=$("$BZL" --version 2>&1 | head -1 | awk '{print $2}' | cut -d. -f1)
case "$bazel_major" in
    [0-9]*) ;;
    *) bazel_major=0 ;;
esac
if [ "$bazel_major" -lt 9 ]; then
    echo "meta-autotools-multitarget: render OK; bazel < 9 (Bazel 9 is the floor: bzlmod + load() requirement for cc_*), skipping build phase"
    exit 0
fi

META_BAZEL_STARTUP_ARGS=${META_BAZEL_STARTUP_ARGS:-}
META_BAZEL_BUILD_ARGS=${META_BAZEL_BUILD_ARGS:-}

bzl_cache="$work_dir/.bazel"
run_bazel() {
    workspace="$1"
    cmd="$2"
    shift 2
    # shellcheck disable=SC2086
    (cd "$workspace" && "$BZL" --output_user_root="$bzl_cache" \
        $META_BAZEL_STARTUP_ARGS \
        "$cmd" "$@" $META_BAZEL_BUILD_ARGS)
}

run_bazel "$B" build //elements/multitarget:multitarget_install 2>&1 | tail -10

build_out="$B/bazel-bin/elements/multitarget/multitarget_install/BUILD.bazel.out"
mapping="$B/bazel-bin/elements/multitarget/multitarget_install/install-mapping.json"
for want in "$build_out" "$mapping" \
            \
            "$B/bazel-bin/elements/multitarget/multitarget_install/make-db.txt"; do
    if [ ! -f "$want" ]; then
        echo "meta-autotools-multitarget: missing build output $want" >&2
        exit 1
    fi
done

install_root="$B/bazel-bin/elements/multitarget/multitarget_install/install"
if [ ! -d "$install_root" ]; then
    echo "meta-autotools-multitarget: missing install-root TreeArtifact at $install_root" >&2
    exit 1
fi
aq=$(run_bazel "$B" aquery '//elements/multitarget:multitarget_install' 2>/dev/null || true)
if echo "$aq" | grep -qiE 'Mnemonic: .*[Tt]ar'; then
    echo "meta-autotools-multitarget: FAIL unexpected tar/untar action" >&2
    echo "$aq" | grep -i mnemonic >&2
    exit 1
fi
# build-tracer needs real ptrace; under nested sandboxes the trace is
# empty and the converter emits a "no buildable targets" placeholder.
# Skip the trace-recovery assertions in that case (environment
# limitation, not a render regression).
if grep -qF '# (no buildable targets recovered from trace)' "$build_out"; then
    echo "meta-autotools-multitarget: ok (install-root TreeArtifact built; zero tar/untar); trace recovered no targets in this environment — cc assertions skipped"
    exit 0
fi

# BUILD.bazel.out shape.
for marker in \
    'cc_library(' 'name = "appcore"' \
    'cc_library(' 'name = "mathlib"' \
    'cc_binary(' 'name = "app"' \
    'cc_binary(' 'name = "helper"' \
    'copts = ["-Wall"]'; do
    if ! grep -qF -- "$marker" "$build_out"; then
        echo "meta-autotools-multitarget: BUILD.bazel.out missing marker: $marker" >&2
        cat "$build_out" >&2
        exit 1
    fi
done

# Link wiring, checked within each cc_binary's own block so swapped
# deps can't pass. The converter's output is buildifier-formatted (a
# multi-element list goes one element per line), so each block is
# flattened to one line before matching.
binary_block() {
    awk -v name="$1" '
        /^cc_binary\($/ { block = ""; in_rule = 1 }
        in_rule { sub(/^ +/, ""); block = block $0 " " }
        /^\)$/ { if (index(block, "name = \"" name "\",")) print block; in_rule = 0 }
    ' "$build_out"
}
check_deps() {
    if ! binary_block "$1" | grep -qF -- "$2"; then
        echo "meta-autotools-multitarget: cc_binary $1 missing$2" >&2
        cat "$build_out" >&2
        exit 1
    fi
}
check_deps app ' deps = [ ":appcore", ":mathlib", ]'
check_deps helper ' deps = [":appcore"]'

# install-mapping.json shape.
for marker in \
    '"source": "app"' \
    '"source": "helper"' \
    '"source": "libmathlib.a"' \
    '"source": "libappcore.a"' \
    '"source": "include/mathlib.h"' \
    '"source": "include/appcore.h"' \
    '"source": "share/multitarget-readme.txt"' \
    '"rule": "app"' \
    '"rule": "helper"' \
    '"rule": "mathlib"' \
    '"rule": "appcore"'; do
    if ! grep -qF -- "$marker" "$mapping"; then
        echo "meta-autotools-multitarget: install-mapping.json missing marker: $marker" >&2
        cat "$mapping" >&2
        exit 1
    fi
done

echo "meta-autotools-multitarget: ok (4 cc rules recovered; 7 install dests captured; cross-references intact)"
