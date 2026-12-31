#!/bin/sh
# run-survey-bonanza.sh: run the survey of docs/survey-corpus.md with Bonanza.
#
# Like run-survey.sh, but all projects get converted, built and tested by the workers of a
# cluster, at the same time. Projects are those of bonanza/MODULE.bazel. The table has:
#
#   - the lenses for convertibility: how much the converter reports in diagnostic mode
#   - build: whether @corpus_<project>//... builds, which is what `cmake --build` would
#   - test: whether the tests of that pass
#
# Bonanza stops at the first error. So if the build of all projects at once fails, this
# builds them one by one to find out which do. What did build is cached by then.
#
# Usage:
#   scripts/run-survey-bonanza.sh [--out-dir <dir>] [<project> ...]
#
# BONANZA_BAZEL is the command of the client, including startup options if any. It gets a
# command (build or test) and targets as arguments. SURVEY_TEST=0 leaves out tests.
set -eu

out="${SURVEY_OUT_DIR:-/tmp/survey-out}"
if [ "${1:-}" = "--out-dir" ]; then
    out="$2"
    shift 2
fi
client="${BONANZA_BAZEL:-bonanza_bazel}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
cd "$(dirname "$0")/../bonanza"

# The names of repositories don't have any dashes.
declared="$(sed -n '/^corpus\.project(/,/^)/s/^    name = "\(.*\)",$/\1/p' MODULE.bazel)"
projects="${*:-$declared}"

target() {
    printf '@corpus_%s//...' "$(printf %s "$1" | tr - _)"
}

# check COMMAND: writes COMMAND.txt, with the projects for which it succeeds.
check() {
    patterns=""
    for project in $projects; do
        patterns="$patterns $(target "$project")"
    done
    : > "$out/$1.txt"
    # shellcheck disable=SC2086 # The client can have options, and there are several patterns.
    if $client "$1" $patterns > "$out/$1.log" 2>&1; then
        printf '%s\n' $projects > "$out/$1.txt"
        return
    fi
    for project in $projects; do
        # shellcheck disable=SC2086
        if $client "$1" "$(target "$project")" > "$out/$project.$1.log" 2>&1 < /dev/null; then
            echo "$project" >> "$out/$1.txt"
        fi
    done
}

# status COMMAND PROJECT
status() {
    if [ ! -f "$out/$1.txt" ]; then
        echo -
    elif grep -qx -- "$2" "$out/$1.txt"; then
        echo ok
    else
        echo FAIL
    fi
}

rm -f "$out/build.txt" "$out/test.txt"
# shellcheck disable=SC2086
$client build @corpus_survey//print:all > "$out/diagnose.log" 2>&1 || true
tr -d '\r' < "$out/diagnose.log" | sed -n '/SURVEY</,/>END/p' | sed '1d;/>END/,$d' > "$out/diagnose.txt"
if [ ! -s "$out/diagnose.txt" ]; then
    echo "run-survey-bonanza: the diagnosis failed, see $out/diagnose.log" >&2
    exit 1
fi
check build
[ "${SURVEY_TEST:-1}" = 0 ] || check test

{
    echo "# survey run with Bonanza, converter $(git rev-parse --short=12 HEAD)$(git diff --quiet HEAD -- .. || echo -dirty)"
    printf '%s  %5s %5s\n' "$(head -1 "$out/diagnose.txt")" build test
    for project in $projects; do
        printf '%s  %5s %5s\n' "$(grep "^$project " "$out/diagnose.txt")" "$(status build "$project")" "$(status test "$project")"
    done
} | tee "$out/summary.txt"
