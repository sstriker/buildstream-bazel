"""A CMake project, converted to Bazel on a worker.

The repository contains the project's sources with BUILD.bazel files written by
convert-element-cmake, in the layout that scripts/run-survey.sh validates:

    config/BUILD.bazel       settings that select() refers to
    elements/<element>/...   the sources and the converted packages
    conversion/              logs and reports of the converter
"""

load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")

def _cmake_project_impl(rctx):
    root = "elements/" + rctx.attr.element
    rctx.download_and_extract(
        url = rctx.attr.url,
        sha256 = rctx.attr.sha256,
        stripPrefix = rctx.attr.strip_prefix,
        output = root,
    )
    for output, spec in rctx.attr.extra_archives.items():
        url, sha256, strip_prefix = spec
        rctx.download_and_extract(url = url, sha256 = sha256, stripPrefix = strip_prefix, output = output)

    for path in rctx.attr.delete:
        rctx.delete("{}/{}".format(root, path))

    options = {
        "convert_flags": rctx.attr.convert_flags,
        "element": rctx.attr.element,
        "external_root": "external/{}/".format(rctx.name),
        "install_export": rctx.attr.install_export,
        "prune_subdirs": rctx.attr.prune_subdirs,
        "quote_includes": rctx.attr.quote_includes,
        "replace_labels": rctx.attr.replace_labels,
        "source_subdir": rctx.attr.source_subdir,
        "split_packages": rctx.attr.split_packages,
    }
    rctx.file("options.json", json.encode(options))
    command = ["convert-cmake-project", "options.json"]
    if rctx.attr.imports_manifest:
        command.append(rctx.path(rctx.attr.imports_manifest))
    run_in_rootfs(rctx, command)
    rctx.delete("options.json")

cmake_project = repository_rule(
    implementation = _cmake_project_impl,
    attrs = ROOTFS_ATTRS | {
        "convert_flags": attr.string_list(doc = "Extra flags of convert-element-cmake."),
        "delete": attr.string_list(
            doc = "Paths in the archive to leave out, for projects that exceed the worker's limits.",
        ),
        "element": attr.string(mandatory = True, doc = "Name of the package below elements/."),
        "extra_archives": attr.string_list_dict(
            doc = "Other archives to extract: directory in the repository to [url, sha256, strip prefix].",
        ),
        "imports_manifest": attr.label(doc = "Maps targets of other projects to labels."),
        "install_export": attr.bool(default = True, doc = "Convert install(EXPORT)."),
        "prune_subdirs": attr.string_list(
            doc = "<CMakeLists.txt>:<subdir> pairs of add_subdirectory() calls to leave out.",
        ),
        "quote_includes": attr.string_list(
            doc = "Directories to search for quoted headers before any others, such as of vendored libraries.",
        ),
        "replace_labels": attr.string_dict(
            doc = "Labels in BUILD files to replace, such as with targets of other converted projects.",
        ),
        "sha256": attr.string(mandatory = True),
        "source_subdir": attr.string(doc = "Directory that has the top-level CMakeLists.txt."),
        "split_packages": attr.bool(default = True, doc = "Write a BUILD.bazel for each directory."),
        "strip_prefix": attr.string(),
        "url": attr.string(mandatory = True),
    },
)
