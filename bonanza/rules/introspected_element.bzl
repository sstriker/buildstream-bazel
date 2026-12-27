"""Asks the build system of an element what it would build."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")
load("@bonanza_freedesktop_sdk//:stages.bzl", "is_toolchain")
load(":names.bzl", "repository_name")

def source_converter(element):
    """Returns the name of the converter for an element's build system, or None.

    Elements for which there is none get converted based on a recording.
    """
    if element.get("type") != "build":
        return None

    if element["kind"] in ["cmake", "meson", "pyproject"]:
        return element["kind"]

    # Those of kind manual and make run Cargo as well, if they have crates.
    if element["kind"] in ["cargo", "make", "manual"] and [s for s in element["sources"] if s["kind"] == "cargo2"]:
        return "cargo"
    return None

def introspected_name(repository):
    """Returns the name of the introspected_element(), given that of the bst_element()."""
    return "introspected_" + repository.removeprefix("bst_")

def _introspected_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    scripts = str(rctx.path(rctx.attr.script).dirname)
    here = str(rctx.path("."))
    prefix = rctx.name.removesuffix(introspected_name(rctx.attr.repository))
    rctx.file("options.json", json.encode({
        "element": element,
        "package_path": "external/{}{}".format(prefix, rctx.attr.repository),
        "repositories": {
            name: repository_name(name)
            for name in rctx.attr.dependencies
            if not is_toolchain(name, ["/include/"])
        },
    }))
    result = rctx.execute(
        python.command + [
            scripts + "/introspect.py",
            rctx.path(rctx.attr.converter),
            "options.json",
            str(rctx.path(rctx.attr.sources).dirname) + "/sources" if rctx.attr.sources else "none",
            str(rctx.path(rctx.attr.project).dirname) + "/project" if rctx.attr.project else "none",
            str(rootfs.dirname),
            here + "/introspection",
        ] + [
            "{}={}".format(name, artifact_path(rctx, Label(rctx.attr.dependencies[name])))
            for _, names in element["layout"]
            for name in names
        ],
        environment = python.environment | {
            "PYTHONPATH": ":".join([scripts] + [str(rctx.path(m).dirname) for m in rctx.attr.modules]),
        },
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to convert {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.delete("options.json")
    rctx.delete("stage")
    rctx.file("BUILD.bazel", "")

introspected_element = repository_rule(
    implementation = _introspected_element_impl,
    doc = """What the converter for the build system of an element writes, in the directory introspection.

The format is that of introspect.py. This only uses the sources of the element,
and the artifacts of its dependencies. It does not build anything.""",
    attrs = {
        "converter": attr.label(mandatory = True, doc = "The converter, such as convert-element-cargo."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "modules": attr.label_list(doc = "Modules that build_element.py needs for the sources."),
        "project": attr.label(doc = "BUILD file of a project_repo(), if sources refer to it."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "Repository with introspect.py and what it uses."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if anything is to be downloaded."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
