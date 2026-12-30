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
        python.command + [rctx.path(rctx.attr.script), "layout.json", ",".join(rctx.attr.languages), "toolchain"] + [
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
        "languages": attr.string_list(mandatory = True, doc = "Those that it can link programs of. Without any, it can only compile C."),
        "layout": attr.string(mandatory = True, doc = "Where to stage these."),
        "script": attr.label(mandatory = True, doc = "The path of toolchain.py."),
        "stage": attr.string(mandatory = True),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _sdk_toolchains_impl(rctx):
    rctx.file("BUILD.bazel", "\n".join(["""\
toolchain(
    name = "{stage}",
    exec_compatible_with = [
        "@@{constraints}//stages:{stage}",
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    # Also for the compiler of i686, as elements have no other target platform yet.
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    toolchain = "@sdk_toolchain_{stage}//:gcc",
    toolchain_type = "@rules_cc//cc:toolchain_type",
)
""".format(constraints = rctx.attr._stages.repo_name, stage = stage) for stage in rctx.attr.stages]))

sdk_toolchains = repository_rule(
    implementation = _sdk_toolchains_impl,
    doc = """What to register to have targets use the compiler of their stage.

These are not next to the compilers, so that Bonanza only has to build the ones that get used.""",
    attrs = {
        "stages": attr.string_list(mandatory = True),
        "_stages": attr.label(default = "@bonanza_freedesktop_sdk//stages:BUILD.bazel"),
    },
)
