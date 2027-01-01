"""The converters, compiled from this repository's sources, and CMake."""

_GO_URL = "https://dl.google.com/go/go1.25.14.linux-amd64.tar.gz"
_GO_SHA256 = "a21ae5633a269bcd7e90cf767e48225633795e99d831742cbf3397064fee7712"

# Keep in sync with CMAKE_VERSION in the Makefile.
_CMAKE_VERSION = "4.3.3"
_CMAKE_SHA256 = "927b2368a946c37269c3a66225ab00544e756459cdd0b5d0da438694fb9ff802"

_TOOLS = {
    "assemble-artifact": "./cmd/assemble-artifact",
    "build-element": "./cmd/build-element",
    "build-image": "./cmd/build-image",
    "build-tracer": "./cmd/build-tracer",
    "build-units": "./cmd/build-units",
    "compare-image": "./cmd/compare-image",
    "compare-interface": "./cmd/compare-interface",
    "compiler-stand-in": "./cmd/compiler-stand-in",
    "configure-element": "./cmd/configure-element",
    "configure-headers": "./cmd/configure-headers",
    "convert-cmake-project": "./cmd/convert-cmake-project",
    "convert-element": "./cmd/convert-element",
    "convert-element-cargo": "./converter/cmd/convert-element-cargo",
    "convert-element-cmake": "./converter/cmd/convert-element-cmake",
    "convert-element-meson": "./converter/cmd/convert-element-meson",
    "convert-element-pyproject": "./converter/cmd/convert-element-pyproject",
    "convert-element-trace": "./cmd/convert-element-trace",
    "convert-integration": "./cmd/convert-integration",
    "convert-in-steps": "./cmd/convert-in-steps",
    "copy-listed": "./cmd/copy-listed",
    "create-index": "./cmd/create-index",
    "create-rust-toolchain": "./cmd/create-rust-toolchain",
    "create-toolchain": "./cmd/create-toolchain",
    "dry-run-element": "./cmd/dry-run-element",
    "fetch-container-image": "./cmd/fetch-container-image",
    "filter-interface": "./cmd/filter-interface",
    "git-stand-in": "./cmd/git-stand-in",
    "inspect-compiler": "./cmd/inspect-compiler",
    "install-cmake-project": "./cmd/install-cmake-project",
    "integration-replay": "./cmd/integration-replay",
    "integration-stand-in": "./cmd/integration-stand-in",
    "introspect-element": "./cmd/introspect-element",
    "narrow-sources": "./cmd/narrow-sources",
    "plan-integration": "./cmd/plan-integration",
    "recognize-toolchain": "./converter/cmd/recognize-toolchain",
    "run-in-rootfs": "./cmd/run-in-rootfs",
    "run-in-sandbox": "./cmd/run-in-sandbox",
    "stage-cargo2": "./cmd/stage-cargo2",
    "stage-go-mod-vendor": "./cmd/stage-go-mod-vendor",
    "test-element": "./cmd/test-element",
}

def _converter_tools_impl(rctx):
    rctx.download_and_extract(
        url = "https://github.com/Kitware/CMake/releases/download/v{0}/cmake-{0}-linux-x86_64.tar.gz".format(_CMAKE_VERSION),
        sha256 = _CMAKE_SHA256,
        stripPrefix = "cmake-{}-linux-x86_64".format(_CMAKE_VERSION),
        output = "cmake",
    )
    rctx.delete("cmake/bin/ccmake")
    rctx.delete("cmake/bin/cmake-gui")
    rctx.delete("cmake/doc")
    rctx.delete("cmake/man")
    rctx.download_and_extract(url = _GO_URL, sha256 = _GO_SHA256, stripPrefix = "go", output = "go")

    here = str(rctx.path("."))
    for name, package in _TOOLS.items():
        result = rctx.execute(
            # -trimpath, -buildvcs=false and no build ID: equal code should yield
            # equal binaries, so that projects are only converted again if needed.
            [here + "/go/bin/go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", here + "/bin/" + name, package],
            environment = {
                "CGO_ENABLED": "0",
                "GOCACHE": here + "/gocache",
                "GOFLAGS": "-mod=readonly",
                "GOPATH": here + "/gopath",
                "GOTOOLCHAIN": "local",
                "HOME": here,
            },
            timeout = 1800,
            working_directory = str(rctx.path(rctx.attr._go_mod).dirname),
        )
        if result.return_code != 0:
            fail("Failed to build {}: {}".format(name, result.stderr))

    # The module cache is read-only, which rctx.delete() does not deal with.
    rctx.execute(["sh", "-c", "chmod -R u+w gopath && rm -rf go gocache gopath .config"])
    rctx.file("BUILD.bazel", """\
exports_files(glob(["bin/*"]) + ["cmake/bin/cmake"], visibility = ["//visibility:public"])

# What cmake needs to run scripts, next to it.
filegroup(
    name = "cmake_modules",
    srcs = glob(["cmake/share/**"]),
    visibility = ["//visibility:public"],
)
""")

converter_tools = repository_rule(
    implementation = _converter_tools_impl,
    attrs = {"_go_mod": attr.label(default = "@buildstream_bazel//:go.mod")},
)

def _cmake_install_tools_impl(rctx):
    tools = str(rctx.path(rctx.attr._tools).dirname)
    result = rctx.execute(["sh", "-c", 'mkdir bin && cp -a "$0/cmake" . && cp -a "$0/bin/install-cmake-project" "$0/bin/run-in-rootfs" bin/', tools])
    if result.return_code != 0:
        fail("Failed to copy files: " + result.stderr)
    rctx.file("BUILD.bazel")

cmake_install_tools = repository_rule(
    implementation = _cmake_install_tools_impl,
    doc = """What cmake_install() needs of converter_tools().

Repository rules that run commands depend on all files of the repositories that they use.
This prevents that changing any other program installs all projects again.""",
    attrs = {"_tools": attr.label(default = "@converter_tools//:BUILD.bazel")},
)
