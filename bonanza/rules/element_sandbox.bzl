"""The sandbox of an element, for actions."""

load(":introspected_element.bzl", "attempts", "interface_name", "introspection_path")
load(":names.bzl", "repository_name")

_ENTER = """\
#!/bin/sh
# Runs a command in the sandbox of {name}. Its current directory remains the same.
case "$0" in
/*) root="${{0%/external/*}}" ;;
*) root="$PWD" ;;
esac
rootfs="$root/{rootfs}"
libraries="$rootfs/root/usr/lib/x86_64-linux-gnu"
PYTHONHOME="$rootfs/root/usr" PYTHONPATH="$root/{scripts}" exec \\
    "$libraries/ld-linux-x86-64.so.2" --library-path "$libraries" "$rootfs/root/usr/bin/python3.12" -B \\
    "$root/{scripts}/in_sandbox.py" "$root/{here}/sandbox.json" "$root" "$PWD" "$rootfs" "$@"
"""

_BUILD = """\
package(default_visibility = ["//visibility:public"])

exports_files(["enter.sh"])

# Everything that enter.sh uses.
filegroup(
    name = "files",
    srcs = {files},
)
"""

def sandbox_name(element):
    return "sandbox_" + repository_name(element).removeprefix("bst_")

def _directory(label):
    return "external/" + label.repo_name

def _element_sandbox_impl(rctx):
    prefix = rctx.name.removesuffix(sandbox_name(rctx.attr.element_name))

    def repository(name):
        return Label("@@{}{}//:BUILD.bazel".format(prefix, name))

    # Elements of which nothing gets used that needs to be built don't need to be.
    artifacts = {name: build_file.same_package_label("artifact") for name, build_file in rctx.attr.dependencies.items()}
    introspection = introspection_path(rctx, prefix, repository_name(rctx.attr.element_name), attempts(rctx.attr.converter))
    sufficing = introspection.get_child("sandbox.json")
    if sufficing.exists:
        for name in json.decode(rctx.read(sufficing)):
            artifacts[name] = repository(interface_name(repository_name(name))).same_package_label("interface")

    # Nothing gets staged here: this only refers to the artifacts.
    rctx.file("sandbox.json", json.encode({
        "artifacts": {
            name: "{}/{}".format(_directory(label), label.name)
            for name, label in artifacts.items()
        },
        "environment": json.decode(rctx.attr.environment),
        "layout": json.decode(rctx.attr.layout),
    }))
    rctx.file("enter.sh", _ENTER.format(
        here = "external/" + rctx.name,
        name = rctx.attr.element_name,
        rootfs = _directory(rctx.attr._enter),
        scripts = _directory(rctx.attr.script),
    ), executable = True)
    rctx.file("BUILD.bazel", _BUILD.format(
        files = json.encode_indent(
            [
                "sandbox.json",
                str(rctx.attr._enter),
                str(rctx.attr._rootfs),
            ] + [
                str(rctx.attr.script.same_package_label(name))
                for name in ["build_element.py", "in_sandbox.py", "namespaces.py"]
            ] + [
                str(label)
                for label in artifacts.values()
            ],
            indent = "    ",
            prefix = "    ",
        ),
    ))

element_sandbox = repository_rule(
    implementation = _element_sandbox_impl,
    doc = """Lets actions run programs of the elements that an element depends on.

It has the interfaces of those of which no such programs, or what these use, are needed.

Prefix the command with the path of enter.sh, and declare files as input. These
are the artifacts as a whole: workers only load what programs read.""",
    attrs = {
        "converter": attr.string(mandatory = True, doc = "Name of the converter for its build system."),
        "dependencies": attr.string_keyed_label_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element_name": attr.string(mandatory = True),
        "environment": attr.string(mandatory = True, doc = "Variables to set, as a JSON object."),
        "layout": attr.string(mandatory = True, doc = "Where to stage these, in the format of resolve.py."),
        "script": attr.label(mandatory = True, doc = "The path of in_sandbox.py."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
        "_rootfs": attr.label(default = "@ubuntu_rootfs//:rootfs"),
    },
)
