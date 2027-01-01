"""The CUDA toolkit in one directory, for CMake to find at the time of conversion.

Converted targets use the toolkit of rules_cuda instead, which has a repository for each
component. Both get these from NVIDIA, as listed in a "redistrib" file for each version.
"""

# What targets need besides the ones of rules_cuda: it knows neither cuda_profiler_api.h nor
# the library of the compiler.
_BUILD_FILE = """\
load("@rules_cc//cc:defs.bzl", "cc_library")

package(default_visibility = ["//visibility:public"])

cc_library(
    name = "headers",
    hdrs = ["prefix/include/cuda_profiler_api.h"],
    includes = ["prefix/include"],
    deps = ["@cuda//:cuda_headers"],
)

cc_library(
    name = "nvvm",
    srcs = ["prefix/nvvm/lib64/libnvvm.so.4"],
    hdrs = ["prefix/nvvm/include/nvvm.h"],
    includes = ["prefix/nvvm/include"],
)

filegroup(
    name = "prefix",
    srcs = glob(["prefix/**"]),
)
"""

def _cuda_toolkit_impl(rctx):
    rctx.download(url = rctx.attr.url, output = "redist.json", sha256 = rctx.attr.sha256)
    redist = json.decode(rctx.read("redist.json"))
    downloads = []
    for name in rctx.attr.components:
        archive = redist[name]["linux-x86_64"]
        downloads.append(rctx.download(
            url = rctx.attr.url.rpartition("/")[0] + "/" + archive["relative_path"],
            output = "archives/{}.tar.xz".format(name),
            sha256 = archive["sha256"],
            block = False,
        ))
    for download in downloads:
        download.wait()
    result = rctx.execute(["sh", "-c", """
        set -e
        mkdir -p prefix/lib
        ln -s lib prefix/lib64
        for archive in archives/*; do
            tar --extract --no-same-owner --strip-components=1 --file "$archive" --directory prefix
            rm "$archive"
            for name in "$@"; do
                for library in prefix/lib/lib"$name"*; do
                    [ -L "$library" ] || [ ! -e "$library" ] || : > "$library"
                done
            done
        done
    """, "sh"] + rctx.attr.empty_libraries, timeout = 1800)
    if result.return_code != 0:
        fail("Failed to extract the CUDA toolkit: " + result.stderr)
    rctx.delete("archives")
    rctx.delete("redist.json")
    rctx.file("BUILD.bazel", _BUILD_FILE)

cuda_toolkit = repository_rule(
    implementation = _cuda_toolkit_impl,
    attrs = {
        "components": attr.string_list(mandatory = True, doc = "Names of components in the redistrib file."),
        "empty_libraries": attr.string_list(doc = "Prefixes of the names of libraries to replace by empty files. These take several gigabytes, and CMake only looks whether they exist."),
        "sha256": attr.string(mandatory = True),
        "url": attr.string(mandatory = True, doc = "URL of the redistrib file, which the ones of components are relative to."),
    },
)
