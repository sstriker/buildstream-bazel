"""A CMake project, converted to Bazel on a worker.

The repository contains the project's sources with BUILD.bazel files written by
convert-element-cmake, in the layout that scripts/run-survey.sh validates:

    config/BUILD.bazel       settings that select() refers to
    elements/<element>/...   the sources and the converted packages
    conversion/              logs and reports of the converter

A cmake_survey() only has the latter. It runs the converter such that it reports all that it
can't express, instead of refusing the project: see docs/survey-corpus.md.
"""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "load_together")
load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")

def _run(rctx, diagnose):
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
        "command_srcs": rctx.attr.command_srcs,
        "convert_flags": rctx.attr.convert_flags,
        "diagnose": diagnose,
        "element": rctx.attr.element,
        "external_root": "external/{}/".format(rctx.name),
        "extra_deps": rctx.attr.extra_deps,
        "install_export": rctx.attr.install_export,
        "prefixes": {directory: str(marker) for marker, directory in rctx.attr.prefixes.items()},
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

def _cmake_project_impl(rctx):
    _run(rctx, diagnose = False)

def _cmake_survey_impl(rctx):
    _run(rctx, diagnose = True)
    rctx.delete("elements")
    rctx.file("BUILD.bazel", """\
filegroup(
    name = "reports",
    srcs = glob(["conversion/**"]),
    visibility = ["//visibility:public"],
)
""")

_ATTRS = ROOTFS_ATTRS | {
    "command_srcs": attr.string_list_dict(
        doc = "Files that commands read without CMake knowing: text in the commands to patterns of files.",
    ),
    "convert_flags": attr.string_list(doc = "Extra flags of convert-element-cmake."),
    "delete": attr.string_list(
        doc = "Paths in the archive to leave out, for projects that exceed the worker's limits.",
    ),
    "element": attr.string(mandatory = True, doc = "Name of the package below elements/."),
    "extra_archives": attr.string_list_dict(
        doc = "Other archives to extract: directory in the repository to [url, sha256, strip prefix].",
    ),
    "extra_deps": attr.string_list_dict(
        doc = "Dependencies that the project doesn't declare, such as headers that it assumes are in /usr/include: label of a target to labels.",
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
}

cmake_project = repository_rule(
    implementation = _cmake_project_impl,
    attrs = _ATTRS,
)

cmake_survey = repository_rule(
    implementation = _cmake_survey_impl,
    attrs = _ATTRS,
)

_COLUMNS = ["rejections", "blocking", "idioms", "coverage", "todos"]

def _pad(text, width, left = False):
    padding = " " * max(width - len(text), 0)
    return text + padding if left else padding + text

def _survey_summary_impl(rctx):
    # All of the projects get converted at this point.
    directories = {name: rctx.path(marker).dirname for marker, name in rctx.attr.surveys.items()}
    load_together(rctx)
    surveys = {
        name: json.decode(rctx.read(directories[name].get_child("conversion").get_child("survey.json")))
        for name in sorted(directories)
    }
    width = max([len(name) for name in surveys])
    lines = [_pad("project", width, left = True) + "".join([_pad(c, 12) for c in _COLUMNS]) + "  status"]
    for name, survey in surveys.items():
        lines.append(_pad(name, width, left = True) + "".join([
            _pad(str(int(survey[column])) if survey["status"] == "ok" else "-", 12)
            for column in _COLUMNS
        ]) + "  " + survey["status"])
    rctx.file("summary.txt", "\n".join(lines) + "\n")

    # Bonanza does not download what gets built, but does show errors.
    rctx.file("print/summary.bzl", "SUMMARY = " + json.encode(lines))
    rctx.file("print/BUILD.bazel", """\
load(":summary.bzl", "SUMMARY")

fail("SURVEY<\\n" + "\\n".join(SUMMARY) + "\\n>END")
""")
    rctx.file("BUILD.bazel", """\
exports_files(["summary.txt"])

filegroup(
    name = "reports",
    srcs = {},
    visibility = ["//visibility:public"],
)
""".format(json.encode([str(marker.same_package_label("reports")) for marker in rctx.attr.surveys])))

survey_summary = repository_rule(
    implementation = _survey_summary_impl,
    doc = """A table with how much there is in the reports of each cmake_survey().

The package "print" always fails, with an error that has the table.""",
    attrs = {
        "surveys": attr.label_keyed_string_dict(doc = "BUILD.bazel of each, and the name of the project."),
    },
)
