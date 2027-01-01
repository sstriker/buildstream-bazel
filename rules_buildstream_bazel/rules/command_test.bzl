"""Runs a command that a build system has as a test.

`make check`, for example, can run scripts, compare what programs write, or check that one of
them fails. Such commands expect to find files and programs in the same places as in the tree
that the project got built in, and can write files there. This rule thus runs them in a new
directory that has these in the right places:

    command_test(
        name = "script",
        command = "sh ../test/script.sh | diff - expected",
        data = glob(["test/**"]),
        directory = "test",
        programs = {":tool": "src/tool"},
    )

`cc_test()` is the better choice for programs that don't need any of this.
"""

def _quote(text):
    return "'" + text.replace("'", "'\\''") + "'"

def _path(file, package):
    """Returns the path of a file relative to its package, or its repository if that is another one."""
    path = file.short_path
    if path.startswith("../"):
        path = path.split("/", 2)[2]
    return path.removeprefix(package + "/")

def _directory(path):
    return path.rpartition("/")[0] or "."

_FUNCTIONS = """\
#!/bin/sh
runfiles=$PWD
tree=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/tree.XXXXXX") && tree=$(cd "$tree" && pwd -P) || exit 1
copy() {
    directory=$tree/$1
    shift
    mkdir -p "$directory" && cp -RL "$@" "$directory" || exit 1
}
# Programs can find their libraries this way.
link() {
    mkdir -p "$(dirname "$tree/$2")" && ln -s "$runfiles/$1" "$tree/$2" || exit 1
}
"""

# Files that configure scripts create tend to have the path of the tree.
_REPLACE = """\
expand() {
    printf '%s\\n' "$1" | sed "s|$root|$tree|g"
}
grep -rlIF -e "$root" "$tree" | while IFS= read -r file; do
    sed -i "s|$root|$tree|g" "$file"
done
"""

_RUN = """\
sh {options} "$command" < /dev/null
status=$?
"""

_SKIPPABLE = """\
if [ $status = 77 ]; then
    echo "This test got skipped."
    exit 0
elif [ $status = 99 ]; then
    echo "This test couldn't run."
    exit 1
fi
"""

_MUST_FAIL = """\
if [ $status = 0 ]; then
    echo "This command should have failed."
    exit 1
fi
exit 0
"""

def _command_test_impl(ctx):
    package = ctx.label.package
    script = [_FUNCTIONS]
    directories = {}
    for file in ctx.files.data:
        directories.setdefault(_directory(_path(file, package)), []).append(file.short_path)
    for directory in sorted(directories):
        script.append("copy {} \\\n    {}\n".format(
            _quote(directory),
            " \\\n    ".join([_quote(path) for path in directories[directory]]),
        ))
    runfiles = ctx.runfiles(files = ctx.files.data)
    for target, path in ctx.attr.programs.items():
        info = target[DefaultInfo]
        program = info.files_to_run.executable or info.files.to_list()[0]
        script.append("link {} {}\n".format(_quote(program.short_path), _quote(path)))
        runfiles = runfiles.merge(ctx.runfiles(files = [program])).merge(info.default_runfiles)
    script.append("chmod -R u+w \"$tree\"\n")

    if ctx.attr.root:
        script.append("root={}\n".format(_quote(ctx.attr.root)))
        script.append(_REPLACE)
    value = "\"$(expand {})\"" if ctx.attr.root else "{}"
    for name, text in sorted(ctx.attr.env.items()):
        script.append("export {}={}\n".format(name, value.format(_quote(text))))
    script.append("command={}\n".format(value.format(_quote(ctx.attr.command))))
    directory = _quote(ctx.attr.directory or ".")
    script.append("mkdir -p \"$tree\"/{0} && cd \"$tree\"/{0} || exit 1\n".format(directory))
    script.append(_RUN.format(options = "-ec" if ctx.attr.exit_on_error else "-c"))
    if ctx.attr.skippable:
        script.append(_SKIPPABLE)
    script.append(_MUST_FAIL if ctx.attr.must_fail else "exit $status\n")

    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(executable, "".join(script), is_executable = True)
    return [DefaultInfo(executable = executable, runfiles = runfiles)]

command_test = rule(
    implementation = _command_test_impl,
    attrs = {
        "command": attr.string(
            doc = "What to have the shell run.",
            mandatory = True,
        ),
        "data": attr.label_list(
            doc = "Files that the command uses. They have the same path as in this package.",
            allow_files = True,
        ),
        "directory": attr.string(
            doc = "Where to run the command, relative to this package.",
        ),
        "env": attr.string_dict(
            doc = "Variables to set.",
        ),
        "exit_on_error": attr.bool(
            doc = "Whether the first command that fails ends the shell.",
        ),
        "must_fail": attr.bool(
            doc = "Whether the command needs to fail for the test to pass.",
        ),
        "programs": attr.label_keyed_string_dict(
            doc = "Programs that the command uses, with their path relative to this package. These can also be files that are elsewhere in this package.",
            allow_files = True,
        ),
        "root": attr.string(
            doc = "The path of the tree that the command and files have been written for. That of the actual one replaces it.",
        ),
        "skippable": attr.bool(
            doc = "Whether status 77 is for a test that got skipped, and 99 for one that couldn't run, as Automake and Meson have it.",
        ),
    },
    doc = "Runs a command in a tree with some files and programs.",
    test = True,
)
