#!/bin/sh
# meta-command-test.sh — build gate for command_test(), the rule for tests that are commands of
# a build system (rules_buildstream_bazel/rules/command_test.bzl).
#
# Bazel runs tests that should pass, and ones that should fail: a rule that lets everything pass
# wouldn't be noticed otherwise. Needs bazel >= 7.

set -eu

repo_root="$(cd "$(dirname "$0")/.." && pwd)"

if command -v bazel >/dev/null; then
    BZL=bazel
elif command -v bazelisk >/dev/null; then
    BZL=bazelisk
else
    echo "ok  meta-command-test: bazel not on PATH, skipping"
    exit 0
fi
if ! bazel_version_out=$("$BZL" version 2>&1); then
    echo "FAIL: '$BZL version' failed:"; printf '%s\n' "$bazel_version_out" | sed 's/^/   /'; exit 1
fi
bazel_major=$(printf '%s\n' "$bazel_version_out" | awk -F': ' '/^Build label:/{print $2; exit}' | cut -d. -f1)
case "$bazel_major" in [0-9]*) ;; *) bazel_major=0 ;; esac
if [ "$bazel_major" -lt 7 ]; then
    echo "ok  meta-command-test: bazel < 7, skipping"
    exit 0
fi

work_dir="$(mktemp -d)"
trap 'chmod -R u+w "$work_dir"; rm -rf "$work_dir"' EXIT
mkdir -p "$work_dir/ws/p/t"
cd "$work_dir/ws"
cat > MODULE.bazel <<EOF
module(name = "command_test_gate")
bazel_dep(name = "rules_buildstream_bazel", version = "0.0.0")
local_path_override(module_name = "rules_buildstream_bazel", path = "$repo_root/rules_buildstream_bazel")
EOF
echo "it's here" > "p/t/a b"
echo "root=/original/tree" > p/t/config
cat > p/t/script.sh <<'EOF'
#!/bin/sh
# Writes to the current directory, runs a program of the build, and reads files next to it.
set -e
. ./config
test "$root" = "$ROOT"
test -f "$root/t/config"
echo changed > config
../src/tool > out
grep here out
exit "$1"
EOF
chmod +x p/t/script.sh
cat > p/BUILD.bazel <<'EOF'
load("@rules_buildstream_bazel//rules:command_test.bzl", "command_test")

genrule(
    name = "tool",
    outs = ["tool.sh"],
    cmd = "printf '#!/bin/sh\\ncat \"../t/a b\"\\n' > $@",
    executable = True,
)

[
    command_test(
        name = name,
        command = "./script.sh " + status,
        data = glob(["t/**"]),
        directory = "t",
        env = {"ROOT": "/original/tree"},
        must_fail = "must_fail" in name,
        programs = {":tool": "src/tool"},
        root = "/original/tree",
        skippable = name.startswith("skippable"),
    )
    for name, status in {
        "pass": "0",
        "pass_skippable": "0",
        "skippable_pass_skipped": "77",
        "pass_must_fail": "1",
        "fail": "1",
        "fail_skipped": "77",
        "fail_must_fail": "0",
        "skippable_fail_must_fail": "99",
    }.items()
]

command_test(
    name = "pass_quotes",
    command = "echo \"it's here\" | cmp - 'a b'",
    data = ["t/a b"],
    directory = "t",
)

command_test(
    name = "fail_first",
    command = "false; true",
    exit_on_error = True,
)

command_test(
    name = "pass_last",
    command = "false; true",
)
EOF
# shellcheck disable=SC2086
"$BZL" --output_user_root="$work_dir/.bzcache" ${META_BAZEL_STARTUP_ARGS:-} \
    test ${META_BAZEL_BUILD_ARGS:-} --keep_going --test_output=errors //p:all > "$work_dir/log" 2>&1 || true
"$BZL" --output_user_root="$work_dir/.bzcache" ${META_BAZEL_STARTUP_ARGS:-} shutdown > /dev/null 2>&1 || true

result() {
    sed -n "s/^\/\/p:\([a-z_]*\) .*$1 in .*/\1/p" "$work_dir/log" | sort | tr '\n' ' '
}
passed="$(result PASSED)"
failed="$(result FAILED)"
if [ "$passed" != "pass pass_last pass_must_fail pass_quotes pass_skippable skippable_pass_skipped " ] ||
    [ "$failed" != "fail fail_first fail_must_fail fail_skipped skippable_fail_must_fail " ]; then
    echo "FAIL: passed: $passed; failed: $failed"
    sed 's/^/   /' "$work_dir/log"
    exit 1
fi
echo "ok  meta-command-test: the right tests pass and fail"
