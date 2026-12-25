"""An element of a BuildStream project, converted to Bazel on a worker.

The repository contains the sources of the element, with a BUILD.bazel file for
them. In addition it has these, for elements that depend on it:

    conversion/exports.json    labels of the libraries that it has
    conversion/prefix          what the element installs

Unlike with Bazel, no separate project has to run the converters first: Bonanza
evaluates this rule on a worker, once a target refers to the repository.
"""

load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")

def _bst_element_impl(rctx):
    options = {
        "dependencies": [
            str(rctx.path(marker).dirname)
            for marker in rctx.attr.dependencies
        ],
        "element": json.decode(rctx.attr.element),
        # Commands get executed in the parent directory of external/.
        "package_path": "external/" + rctx.name,
        "project": str(rctx.path(rctx.attr.project).dirname) + "/project" if rctx.attr.project else "",
        "repository": rctx.attr.repository,
        "sources": str(rctx.path(rctx.attr.sources).dirname) + "/sources" if rctx.attr.sources else "",
    }
    rctx.file("options.json", json.encode(options))
    rctx.execute(["mkdir", "-p", "build", "conversion/prefix"])
    here = str(rctx.path("."))
    run_in_rootfs(
        rctx,
        [
            "python3",
            rctx.path(rctx.attr._convert),
            "options.json",
            rctx.path(rctx.attr._build_element),
        ],
        binds = options["dependencies"] + [
            path
            for path in [options["project"], options["sources"]]
            if path
        ] + [
            # The commands of elements refer to these.
            "{}/build:{}".format(here, options["element"]["build-root"]),
            "{}/conversion/prefix:{}".format(here, options["element"]["install-root"]),
        ],
        namespaces = True,
    )
    rctx.delete("options.json")

bst_element = repository_rule(
    implementation = _bst_element_impl,
    attrs = ROOTFS_ATTRS | {
        "dependencies": attr.label_list(
            doc = "BUILD files of the repositories of elements that this one depends on.",
        ),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "project": attr.label(doc = "BUILD file of a project_repo(), if sources refer to it."),
        "repository": attr.string(mandatory = True, doc = "What others refer to this repository by."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if anything is to be downloaded."),
        "_build_element": attr.label(default = "@bonanza_freedesktop_sdk//:build_element.py"),
        "_convert": attr.label(default = "//:convert_element.py"),
    },
)
