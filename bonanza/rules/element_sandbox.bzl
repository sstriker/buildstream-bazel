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
exec "$root/{program}" {sandbox} "$root" "$PWD" "$root/{rootfs}" "$@"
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

_BUILD_WITH_ACTIONS = """\
load("@bonanza_rules//:sandbox_files.bzl", "sandbox_files")

package(default_visibility = ["//visibility:public"])

exports_files(["enter.sh"])

sandbox_files(
    name = "files",
    artifacts = {artifacts},
    environment = {environment},
    layout = {layout},
    srcs = {srcs},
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
    artifacts = dict(rctx.attr.action_targets) or {
        name: build_file.same_package_label("artifact")
        for name, build_file in rctx.attr.dependencies.items()
    }
    introspection = introspection_path(rctx, prefix, repository_name(rctx.attr.element_name), attempts(rctx.attr.converter))
    sufficing = introspection.get_child("sandbox.json")
    if sufficing.exists:
        for name in json.decode(rctx.read(sufficing)):
            artifacts[name] = repository(interface_name(repository_name(name))).same_package_label("interface")

    here = "external/" + rctx.name
    sandbox = '"$root/{}/sandbox.json"'.format(here)
    srcs = [str(rctx.attr.program), str(rctx.attr._enter), str(rctx.attr._rootfs)]
    if rctx.attr.action_targets:
        # Only actions know where the artifacts are. There is a single configuration of these
        # files among the inputs of an action.
        sandbox = '"$root"/bazel-out/*/bin/{}/sandbox.json'.format(here)
        rctx.file("BUILD.bazel", _BUILD_WITH_ACTIONS.format(
            artifacts = repr({str(label): name for name, label in artifacts.items()}),
            environment = repr(rctx.attr.environment),
            layout = repr(rctx.attr.layout),
            srcs = repr(srcs),
        ))

    rctx.file("enter.sh", _ENTER.format(
        name = rctx.attr.element_name,
        program = "{}/{}".format(_directory(rctx.attr.program), rctx.attr.program.name),
        rootfs = _directory(rctx.attr._enter),
        sandbox = sandbox,
    ), executable = True)
    if rctx.attr.action_targets:
        return

    # Nothing gets staged here: this only refers to the artifacts.
    rctx.file("sandbox.json", json.encode({
        "artifacts": {
            name: "{}/{}".format(_directory(label), label.name)
            for name, label in artifacts.items()
        },
        "environment": json.decode(rctx.attr.environment),
        "layout": json.decode(rctx.attr.layout),
    }))
    rctx.file("BUILD.bazel", _BUILD.format(
        files = json.encode_indent(
            ["sandbox.json"] + srcs + [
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
        "action_targets": attr.string_dict(doc = "Targets that have the artifact of each, for if there is a stored_description()."),
        "converter": attr.string(mandatory = True, doc = "Name of the converter for its build system."),
        "dependencies": attr.string_keyed_label_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element_name": attr.string(mandatory = True),
        "environment": attr.string(mandatory = True, doc = "Variables to set, as a JSON object."),
        "layout": attr.string(mandatory = True, doc = "Where to stage these, in the format of resolve.py."),
        "program": attr.label(mandatory = True, doc = "The program run-in-sandbox."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
        "_rootfs": attr.label(default = "@ubuntu_rootfs//:rootfs"),
    },
)
