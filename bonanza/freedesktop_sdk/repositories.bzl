"""Repositories for a BuildStream project, its sources and its elements."""

# A directory, so that its files don't become targets.
_BUILD = """\
exports_files(
    ["{}"],
    visibility = ["//visibility:public"],
)
"""

def _project_repo_impl(rctx):
    rctx.download_and_extract(
        url = "https://gitlab.com/freedesktop-sdk/freedesktop-sdk/-/archive/{0}/freedesktop-sdk-{0}.tar.gz".format(rctx.attr.commit),
        stripPrefix = "freedesktop-sdk-" + rctx.attr.commit,
        output = "project",
    )
    rctx.file("BUILD.bazel", _BUILD.format("project"))

project_repo = repository_rule(
    implementation = _project_repo_impl,
    attrs = {"commit": attr.string(mandatory = True)},
)

def _element_sources_impl(rctx):
    rctx.file("sources.json", rctx.attr.sources)
    fetch = rctx.path(rctx.attr._fetch)
    binds = [str(fetch.dirname)]
    for path in ["/etc/hosts", "/etc/resolv.conf", "/etc/ssl/certs"]:
        if rctx.path(path).exists:
            binds.append(path)
    result = rctx.execute(
        [rctx.path(rctx.attr._enter), "python3", fetch, "sources.json", "sources"],
        environment = {"BIND": " ".join(binds)},
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to download the sources of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.file("BUILD.bazel", _BUILD.format("sources"))

element_sources = repository_rule(
    implementation = _element_sources_impl,
    attrs = {
        "sources": attr.string(mandatory = True, doc = "The sources, in the format of resolve.py."),
        "_fetch": attr.label(default = "@bonanza_sources//:fetch.py"),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def sources_name(element):
    """Returns the name of the repository with the sources of an element."""
    return "src_" + element.removesuffix(".bst").replace("/", "_").replace(":", "_").replace("+", "x").replace(".", "_")

def has_downloads(element):
    """Returns whether not all sources of an element are part of the project itself."""
    return bool([s for s in element["sources"] if "path" not in s or "urls" in s])

def refers_to_project(element):
    """Returns whether any sources of an element are part of the project itself."""
    return bool([s for s in element["sources"] if "path" in s and "urls" not in s])

def _package(name):
    return name.removesuffix(".bst").replace(":", "/")

# Modules of build_element.py for kinds of sources and types of elements.
_MODULES = {
    "cargo2": "cargo_vendor.py",
    "collect_integration": "images.py",
    "compose": "images.py",
    "flatpak_image": "images.py",
    "go_mod_vendor": "go_vendor.py",
}

def _elements_repo_impl(rctx):
    lock = json.decode(rctx.read(rctx.attr.lock))
    for name, element in lock["elements"].items():
        package = _package(name)
        public = element["public"]
        public |= {key: lock[key][public[key]] for key in ["environment", "split-rules"]}
        rctx.file(package + "/element.json", json.encode(element))
        attributes = {
            "name": package.rpartition("/")[2],
            "dependencies": {
                "//" + _package(dependency): dependency
                for _, dependencies in element["layout"]
                for dependency in dependencies
            },
            "element": "element.json",
        }
        if name in rctx.attr.repositories:
            attributes["sources"] = "@{}//:sources".format(rctx.attr.repositories[name])
        if refers_to_project(element):
            attributes["project"] = "@project//:project"
        modules = {
            _MODULES[kind]: None
            for kind in [element.get("type")] + [s["kind"] for s in element["sources"]]
            if kind in _MODULES
        }
        if modules:
            attributes["modules"] = ["@bonanza_freedesktop_sdk//:" + m for m in modules]
        recording = ""
        if element.get("type") == "build":
            attributes["tracer"] = "@converter_tools//:bin/build-tracer"
            recording = """
bst_recording(
    name = "{0}.recording",
    element = ":{0}",
)
""".format(attributes["name"])

        # All elements in a single package would exceed the maximum size of
        # BUILD files.
        rctx.file(package + "/BUILD.bazel", """\
load("@bonanza_freedesktop_sdk//:element.bzl", "bst_element", "bst_recording")

package(default_visibility = ["//visibility:public"])

bst_element(
{})
{}""".format("".join(["    {} = {},\n".format(k, repr(v)) for k, v in attributes.items()]), recording))
    rctx.file("BUILD.bazel", "")

elements_repo = repository_rule(
    implementation = _elements_repo_impl,
    attrs = {
        "lock": attr.label(mandatory = True),
        "repositories": attr.string_dict(doc = "Names of the repositories with the sources of elements."),
    },
)
