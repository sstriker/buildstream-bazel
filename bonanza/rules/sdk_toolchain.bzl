"""A repository with a compiler of freedesktop-sdk, for use without a sandbox."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")
load("@bonanza_freedesktop_sdk//:stages.bzl", "SDK_COPTS")

_BUILD = """\
load("@bonanza_freedesktop_sdk//:cc_config.bzl", "sdk_cc_config")
load("@rules_cc//cc:defs.bzl", "cc_toolchain")

package(default_visibility = ["//visibility:public"])

# Directories, instead of thousands of targets.
filegroup(
    name = "files",
    srcs = ["toolchain/bin", "toolchain/gcc", "toolchain/root"],
)

sdk_cc_config(
    name = "config",
    copts = {copts},
    linkopts = [
        "-Wl,-z,relro,-z,now",
        "-Wl,--as-needed",
        # Libraries that are not converted refer to others by name.
        "-Wl,--allow-shlib-undefined",
    ],
    tool_paths = {tool_paths},
)

cc_toolchain(
    name = "gcc",
    all_files = ":files",
    ar_files = ":files",
    as_files = ":files",
    compiler_files = ":files",
    dwp_files = ":files",
    linker_files = ":files",
    objcopy_files = ":files",
    strip_files = ":files",
    supports_param_files = True,
    toolchain_config = ":config",
    toolchain_identifier = "{stage}",
)
"""

def _sdk_toolchain_impl(rctx):
    rctx.file("layout.json", rctx.attr.layout)
    python = rootfs_python(rctx.path(rctx.attr._enter))

    # Don't use the rootfs as the root directory: mounting the repository and
    # artifacts there would prevent creating hard links to files.
    result = rctx.execute(
        python.command + [rctx.path(rctx.attr.script), "layout.json", "toolchain"] + [
            "{}={}".format(name, artifact_path(rctx, build_file))
            for name, build_file in rctx.attr.elements.items()
        ],
        environment = python.environment,
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("Failed to assemble the compiler of {}:\n{}".format(rctx.attr.stage, result.stderr[-4000:]))
    rctx.file("BUILD.bazel", _BUILD.format(
        copts = repr(SDK_COPTS),
        stage = rctx.attr.stage,
        tool_paths = repr({
            name: "toolchain/bin/" + (name if name != "dwp" else "objcopy")
            for name in ["ar", "cpp", "dwp", "gcc", "gcov", "ld", "nm", "objcopy", "objdump", "strip"]
        }),
    ))

sdk_toolchain = repository_rule(
    implementation = _sdk_toolchain_impl,
    attrs = {
        "elements": attr.string_keyed_label_dict(
            mandatory = True,
            doc = "Names of the elements that the compiler consists of, and BUILD files of their artifact().",
        ),
        "layout": attr.string(mandatory = True, doc = "Where to stage these."),
        "script": attr.label(mandatory = True, doc = "The path of toolchain.py."),
        "stage": attr.string(mandatory = True),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
