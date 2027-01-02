"""Repositories of elements of the kind bazel, see authored_element.bzl.

That loads rules_pkg, which projects without such elements have no need for."""

def authored_name(repository):
    """Returns the name of the authored_sources(), given that of the bst_element()."""
    return "authored_" + repository.removeprefix("bst_")

def _authored_sources_impl(rctx):
    options = []
    for module in rctx.attr.modules:
        options += ["-source-programs", str(rctx.path(module).dirname)]
    rctx.file("options.json", json.encode({"element": json.decode(rctx.attr.element), "keep_code": True}))
    if rctx.attr.sources and hasattr(rctx, "watch_tree"):
        # Bonanza does so for all that commands can access.
        rctx.watch_tree(rctx.path(rctx.attr.sources).dirname)
    enter = rctx.path(rctx.attr._enter)
    for command in [
        [rctx.path(rctx.attr.program)] + options + [
            "options.json",
            str(rctx.path(rctx.attr.sources).dirname) + "/sources" if rctx.attr.sources else "none",
            str(enter.dirname),
            str(rctx.path(".")) + "/staged",
        ],
        [enter, "sh", "-c", "find staged/tree -mindepth 1 -maxdepth 1 -exec mv -t . {} + && rm -rf options.json staged"],
    ]:
        result = rctx.execute(command, environment = rctx.attr.environment, timeout = 3600)
        if result.return_code != 0:
            fail("Failed to stage the sources of {}:\n{}".format(rctx.attr.element_name, result.stderr[-4000:]))
    if not rctx.path("BUILD.bazel").exists and not rctx.path("BUILD").exists:
        fail("{} is of the kind bazel, but its sources have no BUILD.bazel".format(rctx.attr.element_name))

authored_sources = repository_rule(
    implementation = _authored_sources_impl,
    doc = """The sources of an element that has BUILD files, as a repository.

These can load rules of the modules that bonanza_rules depends on, such as rules_cc and
rules_pkg, and refer to other elements in @action_sdk.""",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "environment": attr.string_dict(doc = "The action_environment() of the element."),
        "modules": attr.label_list(doc = "Repositories with programs that stage the sources."),
        "program": attr.label(mandatory = True, doc = "The program narrow-sources."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if there are any."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def authored_build_file(name, element, repository):
    """Returns the BUILD file of an element for action_elements().

    Args:
      name: The name of the element.
      element: The element, in the format of resolve.py.
      repository: The canonical name of its authored_sources(), as part of a label.
    """
    target = name.removesuffix(".bst").replace(":", "/").rpartition("/")[2]
    return """load("@bonanza_rules//:authored_element.bzl", "authored_element")

authored_element(
    name = {name},
    element = {element},
    element_name = {element_name},
    installed = {installed},
    visibility = ["//visibility:public"],
)
""".format(
        name = repr(target),
        element = repr(json.encode({key: value for key, value in element.items() if key != "sources"})),
        element_name = repr(name),
        installed = repr("{}//:{}".format(repository, target)),
    )
