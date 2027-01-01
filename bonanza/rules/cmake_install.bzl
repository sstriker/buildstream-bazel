"""A CMake project built and installed by CMake itself.

Lets find_package() of a project that depends on it succeed at the time of
conversion. The build uses the converted or BCR version of the dependency.
"""

load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")

# Commands of a converted project may use scripts of its dependencies.
_BUILD_FILE = """\
filegroup(
    name = "prefix",
    srcs = glob(["prefix/**"]),
    visibility = ["//visibility:public"],
)
"""

def _cmake_install_impl(rctx):
    rctx.download_and_extract(
        url = rctx.attr.url,
        sha256 = rctx.attr.sha256,
        stripPrefix = rctx.attr.strip_prefix,
        output = "src",
    )
    if not rctx.attr.build:
        rctx.execute(["mv", "src", "prefix"])
        rctx.file("BUILD.bazel", _BUILD_FILE)
        return
    run_in_rootfs(rctx, ["install-cmake-project", "src", "prefix", rctx.attr.destination] + rctx.attr.defines)
    rctx.delete("src")
    rctx.file("BUILD.bazel", _BUILD_FILE)

cmake_install = repository_rule(
    implementation = _cmake_install_impl,
    attrs = ROOTFS_ATTRS | {
        "build": attr.bool(default = True, doc = "If not set, provide the sources as they are."),
        "defines": attr.string_list(),
        "destination": attr.string(mandatory = True),
        "sha256": attr.string(mandatory = True),
        "strip_prefix": attr.string(),
        "url": attr.string(mandatory = True),
        "_tools": attr.label(default = "@cmake_install_tools//:BUILD.bazel"),
    },
)
