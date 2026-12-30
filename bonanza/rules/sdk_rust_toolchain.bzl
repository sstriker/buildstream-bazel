"""A repository with the Rust compiler of freedesktop-sdk, for use without a sandbox."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")

_TRIPLE = "x86_64-unknown-linux-gnu"

_BUILD = """\
load("@rules_rust//rust:toolchain.bzl", "rust_stdlib_filegroup", "rust_toolchain")

package(default_visibility = ["//visibility:public"])

filegroup(
    name = "rustc_lib",
    srcs = glob([
        "lib/*",
        "lib/programs/*",
    ]),
)

rust_stdlib_filegroup(
    name = "rust_std",
    # Without the shared library: rules_rust refers to it twice, and in contrast
    # to Bazel, Bonanza does not accept two actions that create the same symlink.
    srcs = glob(["lib/rustlib/{triple}/lib/*.r*"]),
)

rust_toolchain(
    name = "rust",
    binary_ext = "",
    default_edition = "2021",
    dylib_ext = ".so",
    exec_triple = "{triple}",
    # Converted targets have the flags that their elements use.
    opt_level = {{
        "dbg": "0",
        "fastbuild": "0",
        "opt": "3",
    }},
    rust_doc = "bin/rustdoc",
    rust_objcopy = "lib/rustlib/{triple}/bin/rust-objcopy",
    rust_std = ":rust_std",
    rustc = "bin/rustc",
    rustc_lib = ":rustc_lib",
    staticlib_ext = ".a",
    stdlib_linkflags = [
        "-ldl",
        "-lpthread",
    ],
    target_triple = "{triple}",
    version = "{version}",
)
"""

def _sdk_rust_toolchain_impl(rctx):
    if not rctx.attr.elements:
        rctx.file("BUILD.bazel", "# This project doesn't build a Rust compiler.\n")
        return
    rctx.file("layout.json", rctx.attr.layout)
    python = rootfs_python(rctx.path(rctx.attr._enter))
    result = rctx.execute(
        python.command + [rctx.path(rctx.attr.script), "layout.json"] + [
            "{}={}".format(name, artifact_path(rctx, build_file))
            for name, build_file in rctx.attr.elements.items()
        ],
        environment = python.environment,
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("Failed to assemble the Rust compiler:\n" + result.stderr[-4000:])
    rctx.delete("stage")
    rctx.delete("test")
    rctx.file("BUILD.bazel", _BUILD.format(triple = _TRIPLE, version = rctx.read("version").strip()))

sdk_rust_toolchain = repository_rule(
    implementation = _sdk_rust_toolchain_impl,
    attrs = {
        "elements": attr.string_keyed_label_dict(
            mandatory = True,
            doc = "Names of the elements that the compiler consists of, and BUILD files of their artifact().",
        ),
        "layout": attr.string(mandatory = True, doc = "Where to stage these."),
        "script": attr.label(mandatory = True, doc = "The path of rust_toolchain.py."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
