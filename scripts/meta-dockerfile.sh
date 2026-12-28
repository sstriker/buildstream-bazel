#!/bin/sh
# meta-dockerfile.sh — end-to-end gate for convert-dockerfile.
#
# Builds the image of dockerfile/example with bazel (>= 8), from the targets
# that convert-dockerfile writes, and asserts that:
#   1. the program in the image runs, and the layer of the converted project has
#      the same files as when the commands run as they are;
#   2. an edit of a source only compiles that file, without converting or
#      running any command of the project again;
#   3. a project that can't be converted runs as a whole instead.
#
# Needs access to docker.io and snapshot.ubuntu.com, and user namespaces.

set -eu

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

fail() {
    echo "FAIL: $1"
    exit 1
}

# This doesn't need bazel.
(cd dockerfile && go vet ./... && CGO_ENABLED=0 go test ./...) || fail "go test"

bazel="$(command -v bazelisk || command -v bazel || true)"
if [ -z "$bazel" ]; then
    echo "ok: unit tests (skip: no bazel on PATH for the rest)"
    exit 0
fi
if ! unshare --user --map-root-user --mount true 2>/dev/null; then
    echo "ok: unit tests (skip: no user namespaces for the rest)"
    exit 0
fi
ninja="$(command -v ninja || true)"
if [ -z "$ninja" ]; then
    echo "ok: unit tests (skip: no ninja on PATH for the rest)"
    exit 0
fi

work_dir="$(mktemp -d)"
cleanup() {
    (cd "$work_dir/example" 2>/dev/null && "$bazel" clean --expunge >/dev/null 2>&1) || true
    rm -rf "$work_dir"
}
trap cleanup EXIT

# The rules can also download and build these.
make converter >/dev/null
mkdir "$work_dir/tools"
cp build/bin/convert-element-cmake "$ninja" "$work_dir/tools/"
(cd dockerfile && CGO_ENABLED=0 go build -trimpath -o "$work_dir/tools/image-tool" ./rules/image_tool)
export DOCKERFILE_TOOLS="$work_dir/tools"

cp -r dockerfile/example "$work_dir/example"
rm -f "$work_dir"/example/bazel-*
sed -i "s|\"\.\./rules\"|\"$repo_root/dockerfile/rules\"|; s|\"\.\./\.\.\"|\"$repo_root\"|" "$work_dir/example/MODULE.bazel"
cd "$work_dir/example"

# Builds targets, and lists the actions that this ran in $work_dir/actions.
build() {
    if ! "$bazel" build --color=no --curses=no --disk_cache= -s "$@" >"$work_dir/log" 2>&1; then
        tail -40 "$work_dir/log"
        fail "bazel build $*"
    fi
    sed -n "s/^SUBCOMMAND: # .*\[action '\([^']*\)'.*/\1/p" "$work_dir/log" | sort >"$work_dir/actions"
}

# Runs a command in the image.
run_image() {
    (cd "$work_dir" && tools/image-tool run-image example/bazel-bin/app/greeter.tar "$@")
}

# Lists the permissions and names in layers, except for what compilers create.
contents() {
    for layer in "$@"; do
        tar --numeric-owner -tvf "$layer"
    done | awk '$NF !~ /\.o(\.d)?$/ { print $1, $2, $NF }' | sort -u
}

build //app:greeter
[ "$(run_image)" = "Hello, container, from greeter 1.2.0" ] || fail "the program in the image doesn't work"

build //app:build_5_run //app:build_5_run_whole
grep -q "ImageRun //app:build_5_run_whole" "$work_dir/actions" || fail "the commands didn't run"
contents "$("$bazel" cquery --output=files @greeter_build_5_run//_image:layer 2>/dev/null)" >"$work_dir/converted"
contents bazel-bin/app/build_5_run_whole_1.tar bazel-bin/app/build_5_run_whole.tar >"$work_dir/whole"
grep -q " out/bin/greet$" "$work_dir/whole" || fail "the commands didn't install the program"
diff "$work_dir/converted" "$work_dir/whole" || fail "the layers differ"
echo "ok: the image works, and its layer has what the commands create"

sed -i 's/"world"/"universe"/' app/src/names.cc
build //app:greeter
[ "$(grep -c '^Compiling' "$work_dir/actions")" = 1 ] || fail "compiled more than one file: $(cat "$work_dir/actions")"
grep -q "^Compiling src/names.cc" "$work_dir/actions" || fail "didn't compile the edited file"
grep -q "^Linking .*greet$" "$work_dir/actions" || fail "didn't link the program"
grep -q "ImageRun //app:build_" "$work_dir/actions" && fail "ran a command of the project"
[ "$(run_image greet)" = "Hello, universe, from greeter 1.2.0" ] || fail "the edit isn't in the image"
echo "ok: an edit only repeats what depends on it"

sed -i 's/greeting STATIC/greeting SHARED/; s/install(TARGETS greet /install(TARGETS greet greeting /' app/CMakeLists.txt
build //app:greeter
grep -q "runs as a whole: greeting is a shared library" "$work_dir/log" || fail "no message about the shared library"
grep -q "ImageRun //app:build_5_run_whole" "$work_dir/actions" || fail "the project didn't run as a whole"
echo "ok: a project that can't be converted runs as a whole"
