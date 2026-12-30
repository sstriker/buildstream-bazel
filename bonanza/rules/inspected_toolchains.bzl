"""Finds out which toolchains elements have in their sandbox."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")

_BUILD = """\
package(default_visibility = ["//visibility:public"])

exports_files(["toolchains.json"])

# Fails, as Bonanza doesn't download outputs, but does show errors.
genrule(
    name = "report",
    srcs = ["toolchains.json"],
    outs = ["report.txt"],
    cmd = "(echo 'TOOLCHAINS<'; gzip -9nc $< | base64 -w0; echo '>') >&2; exit 1",
    tags = ["manual"],
)
"""

def inspected_name(repository):
    """Returns the name of the inspected_toolchains(), given that of the bst_element()."""
    return "toolchains_" + repository.removeprefix("bst_")

def _inspected_toolchains_impl(rctx):
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    script = rctx.path(rctx.attr.script)
    rctx.file("element.json", rctx.attr.element)
    result = rctx.execute(
        python.command + [
            script,
            script.dirname.get_child("recognize-toolchain"),
            "element.json",
            str(rootfs.dirname),
            "toolchains.json",
        ] + [
            "{}={}".format(name, artifact_path(rctx, Label(label)))
            for name, label in rctx.attr.dependencies.items()
        ],
        environment = python.environment | {"PYTHONPATH": str(script.dirname)},
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("Failed to inspect the toolchains of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.delete("stage")
    rctx.delete("element.json")
    rctx.file("BUILD.bazel", _BUILD)

inspected_toolchains = repository_rule(
    implementation = _inspected_toolchains_impl,
    doc = """The toolchains in the sandbox of an element, as recognize-toolchain describes them.

toolchains.json has what the compilers in there tell about themselves, and which elements
provide what these use. This builds all elements in the sandbox. The target report is for
update_toolchains.py.""",
    attrs = {
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The layout of the element, in the format of resolve.py, and its environment."),
        "script": attr.label(mandatory = True, doc = "The path of inspect_toolchains.py, which is next to recognize-toolchain."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
