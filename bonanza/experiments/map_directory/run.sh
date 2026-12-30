#!/bin/bash
# run.sh DIRECTORY: builds the experiment in a new directory, makes some edits, and
# lists the actions that run after each. It needs Bazel 9, Go, GCC, m4 and unshare.
# With GROUPS_PER_ELEMENT, it doesn't use map_directory().
set -eu
here=$(cd "$(dirname "$0")" && pwd)
directory=$(mkdir -p "$1" && cd "$1" && pwd)
cd "$directory"
[ -z "$(ls -A)" ] || { echo "$directory is not empty" >&2; exit 1; }
mkdir ws sources
(cd "$here" && cp -r element.bzl element.py ordinary.c gen prog "$directory/ws")
(cd "$here/../../.." && CGO_ENABLED=0 go build -o "$directory/ws/stand-in" ./cmd/compiler-stand-in)
if [ -n "${FLEX:-}" ]; then
  cp -r "$FLEX/." sources
else
  curl -fsSL https://github.com/westes/flex/releases/download/v2.6.4/flex-2.6.4.tar.gz -o flex.tar.gz
  echo "e87aae032bf07c26f85ac0ed3250998c37621d95f8bd748b31f15b33c45ee995  flex.tar.gz" | sha256sum -c --quiet
  tar xzf flex.tar.gz --strip-components=1 -C sources
fi
cd ws
cp "$here/flex.BUILD" flex.BUILD
cp "$here/experiment.BUILD" BUILD.bazel
cat > MODULE.bazel <<EOF
bazel_dep(name = "rules_cc", version = "0.2.14")

new_local_repository = use_repo_rule("@bazel_tools//tools/build_defs/repo:local.bzl", "new_local_repository")

new_local_repository(
    name = "flex",
    build_file = "//:flex.BUILD",
    path = "$directory/sources",
)
EOF

build() {
  local start=$(date +%s.%N)
  bazel --output_user_root="$directory/out" build --disk_cache= --jobs=4 --noshow_progress --verbose_failures \
    --//:groups="${GROUPS_PER_ELEMENT:-0}" --execution_log_json_file="$directory/log.json" //:prog //:ordinary > "$directory/build.log" 2>&1 || { tail -30 "$directory/build.log"; exit 1; }
  python3 - "$directory/log.json" "$(echo "$(date +%s.%N) - $start" | bc)" "$1" <<'EOF'
import collections, json, sys
text, at, ran = open(sys.argv[1]).read(), 0, collections.Counter()
while at < len(text.rstrip()):
    spawn, at = json.JSONDecoder().raw_decode(text, at)
    at += len(text[at:]) - len(text[at:].lstrip())
    if not spawn.get("cacheHit"):
        output = spawn["listedOutputs"][0].split("/bin/")[1].removeprefix("external/+new_local_repository+flex/")
        element, _, rest = output.partition(".")
        if element not in ("flex", "gen", "prog"):
            element = "ordinary"
        kind = spawn["mnemonic"]
        if kind == "RunUnit":
            kind = "Compile" if rest.startswith("objects") else "Link " + rest.split("/")[-1]
        ran[element, kind] += 1
print("{}: {:.1f} s".format(sys.argv[3], float(sys.argv[2])))
for element in sorted({e for e, _ in ran}, key=["flex", "gen", "prog", "ordinary"].index):
    print("  {}: {}".format(element, ", ".join(k + (" ({})".format(n) if n > 1 else "") for (e, k), n in ran.items() if e == element)))
EOF
}

edit() { # DESCRIPTION FILE EXPRESSION
  cp "$2" "$directory/before"
  sed -i "$3" "$2"
  cmp -s "$2" "$directory/before" && { echo "no change to $2" >&2; exit 1; }
  build "$1"
}

flex=$directory/sources
build "Everything"
bazel-bin/prog.programs/prog
bazel-bin/ordinary
build "Nothing"
edit "A comment in flex/src/gen.c" "$flex/src/gen.c" '$a /* A comment. */'
edit "A message of flex that no build prints" "$flex/src/main.c" 's/fatal parse error/fatal error/'
edit "A comment that flex writes" "$flex/src/gen.c" 's/must back up/has to back up/'
edit "Code that flex writes" "$flex/src/gen.c" 's/if ( yy_accept\[yy_current_state\] )/if ( yy_cp \&\& yy_accept[yy_current_state] )/'
edit "The library of flex" "$flex/src/libyywrap.c" 's/return 1;/static volatile int one = 1; return one;/'
edit "How gen writes a table" gen/write.c 's/%s},/(%s)},/'
edit "A function of prog" prog/lookup.c 's/return 0/return -1/'
edit "Data of prog" prog/table.txt 's/three=3/three=4/'
edit "A header of flex" "$flex/src/flexdef.h" 's/^#define FLEXDEF_H 1/&\n\n/'
bazel-bin/prog.programs/prog
bazel --output_user_root="$directory/out" shutdown
