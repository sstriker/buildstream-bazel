"""The sources of an element, without the code that conversions don't depend on."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")

def narrowed_name(repository):
    """Returns the name of the narrowed_sources(), given that of the bst_element()."""
    return "narrowed_" + repository.removeprefix("bst_")

def complete_name(repository):
    """Returns the name of the narrowed_sources() that do have all code."""
    return "complete_" + repository.removeprefix("bst_")

def configure_sources_name(repository):
    """Returns the name of the narrowed_sources() that configured_element() uses."""
    return "configure_sources_" + repository.removeprefix("bst_")

def git_name(repository, kind):
    """Returns the name of the narrowed_sources() with either the "description" or "repository" for Git."""
    return "git_{}_{}".format(kind, repository.removeprefix("bst_"))

def _narrowed_sources_impl(rctx):
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    scripts = str(rctx.path(rctx.attr.script).dirname)
    rctx.file("options.json", json.encode({
        "element": json.decode(rctx.attr.element),
        "for_configure": rctx.attr.for_configure,
        "git": rctx.attr.git,
        "keep_code": rctx.attr.keep_code,
        "list_code": rctx.attr.list_code,
    }))
    result = rctx.execute(
        python.command + [
            scripts + "/narrow.py",
            "options.json",
            str(rctx.path(rctx.attr.sources).dirname) + "/sources" if rctx.attr.sources else "none",
            str(rootfs.dirname),
            str(rctx.path(".")) + "/narrowed",
        ],
        environment = python.environment | rctx.attr.environment | {
            "PYTHONPATH": ":".join([scripts] + [str(rctx.path(m).dirname) for m in rctx.attr.modules]),
        },
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to stage the sources of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.delete("options.json")
    rctx.delete("stage")
    rctx.file("BUILD.bazel", "")

narrowed_sources = repository_rule(
    implementation = _narrowed_sources_impl,
    doc = """What conversions get of the sources of an element, in the directory narrowed/tree.

An edit of code leaves this as it is, so doesn't repeat the conversion. The same goes for
another commit, unless the element asks Git about it. See narrow.py.""",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "environment": attr.string_dict(doc = "The action_environment() of the element."),
        "for_configure": attr.bool(doc = "Whether to only leave the contents of files that configuring tends to read."),
        "git": attr.string(doc = "If set, what to write about Git repositories instead: a description, or the repository.", values = ["", "description", "repository"]),
        "keep_code": attr.bool(doc = "Whether to leave all code in place, for projects that read it themselves."),
        "list_code": attr.bool(doc = "Whether to write which files lack their code to narrowed/narrowed.json."),
        "modules": attr.label_list(doc = "Repositories with programs that stage the sources."),
        "script": attr.label(mandatory = True, doc = "Repository with narrow.py and what it uses."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if there are any."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
