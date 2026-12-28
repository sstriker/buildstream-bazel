"""The programs that conversions need."""

_GO_URL = "https://dl.google.com/go/go1.25.14.linux-amd64.tar.gz"
_GO_SHA256 = "a21ae5633a269bcd7e90cf767e48225633795e99d831742cbf3397064fee7712"

_NINJA_URL = "https://github.com/ninja-build/ninja/releases/download/v1.13.2/ninja-linux.zip"
_NINJA_SHA256 = "5749cbc4e668273514150a80e387a957f933c6ed3f5f11e03fb30955e2bbead6"

_TOOLS = ["convert-element-cmake", "image-tool", "ninja"]

def _dockerfile_tools_impl(rctx):
    rctx.file("BUILD.bazel", "exports_files(glob([\"bin/*\"]), visibility = [\"//visibility:public\"])\n")

    # A directory with these programs, for those who change or can't download them.
    local = rctx.getenv("DOCKERFILE_TOOLS")
    if local:
        rctx.file("bin/.keep")
        for name in _TOOLS:
            rctx.watch(local + "/" + name)

            # Sandboxes can hide where these are, such as in /tmp.
            result = rctx.execute(["cp", local + "/" + name, "bin/" + name])
            if result.return_code != 0:
                fail(result.stderr)
        return

    rctx.download_and_extract(url = _NINJA_URL, sha256 = _NINJA_SHA256, output = "bin")
    rctx.download_and_extract(url = _GO_URL, sha256 = _GO_SHA256, stripPrefix = "go", output = "go")
    here = str(rctx.path("."))
    for source in rctx.attr._sources:
        rctx.watch(source)
    for name, directory, sources in [
        ("convert-element-cmake", rctx.path(rctx.attr._go_mod).dirname, ["./converter/cmd/convert-element-cmake"]),
        ("image-tool", rctx.path(rctx.attr._sources[0]).dirname, [s.name for s in rctx.attr._sources]),
    ]:
        result = rctx.execute(
            # As in bonanza/tools/converter_tools.bzl.
            [here + "/go/bin/go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", here + "/bin/" + name] + sources,
            environment = {
                "CGO_ENABLED": "0",
                "GOCACHE": here + "/gocache",
                "GOFLAGS": "-mod=readonly",
                "GOPATH": here + "/gopath",
                "GOTOOLCHAIN": "local",
                "HOME": here,
            },
            timeout = 1800,
            working_directory = str(directory),
        )
        if result.return_code != 0:
            fail("Failed to build {}: {}".format(name, result.stderr))
    rctx.execute(["sh", "-c", "chmod -R u+w gopath && rm -rf go gocache gopath .config"])

dockerfile_tools = repository_rule(
    implementation = _dockerfile_tools_impl,
    attrs = {
        "_go_mod": attr.label(default = "@buildstream_bazel//:go.mod"),
        "_sources": attr.label_list(default = [
            "//image_tool:build_tool.go",
            "//image_tool:convert.go",
            "//image_tool:copy.go",
            "//image_tool:image.go",
            "//image_tool:layers.go",
            "//image_tool:main.go",
            "//image_tool:narrow.go",
            "//image_tool:sandbox.go",
        ]),
    },
)

def _tools_impl(_ctx):
    dockerfile_tools(name = "dockerfile_tools")

tools = module_extension(implementation = _tools_impl)
