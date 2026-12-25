"""An element of a BuildStream project, converted to Bazel on a worker.

The repository contains the sources of the element, with a BUILD.bazel file for
them. Its targets include:

    everything           all libraries and programs that got converted
    installed_headers    a library with the headers that the element installs

In addition it has the directory conversion, which convert_element.py describes.

To know how to compile an element, this has bst_element() of freedesktop-sdk
build it, and record that. The recording tells which other elements it uses, of
which there are typically far fewer than there are in its sandbox. Only those
have to be converted first.
"""

load("@bonanza_freedesktop_sdk//:stages.bzl", "SDK_COPTS", "is_toolchain", "stage_of")
load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")

def repository_name(element):
    """Returns the name of the repository of an element."""
    name = element.removesuffix(".bst")
    for character in ["/", ":", "+", "."]:
        name = name.replace(character, "_")
    return "bst_" + name

def _directory(rctx, label):
    # The repository of the label gets evaluated at this point.
    return str(rctx.path(label).dirname)

def _bst_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    repository = repository_name(rctx.attr.element_name)

    # Repositories of other elements are of the same module extension.
    prefix = rctx.name.removesuffix(repository)

    def package_path(name):
        # Commands get executed in the parent directory of external/.
        return "external/{}{}".format(prefix, repository_name(name))

    def directory(name):
        return _directory(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, repository_name(name))))

    targets = [rctx.attr.artifact] + ([rctx.attr.recording] if rctx.attr.recording else [])
    outputs = rctx.build(targets)
    recording = str(outputs[rctx.attr.recording][0]) if rctx.attr.recording else ""
    dependencies, system_libraries = {}, []
    if recording:
        reads = json.decode(rctx.read(recording + "/reads.json"))
        for name, files in reads.items():
            if is_toolchain(name, files):
                system_libraries += [f for f in files if f.endswith((".a", ".so"))]
            elif name:
                dependencies[name] = {
                    "package_path": package_path(name),
                    "path": directory(name),
                    "repository": repository_name(name),
                }
    parents = []
    if element["type"] in ["compose", "filter"]:
        parents = [directory(name) for _, names in element["layout"] for name in names]
    options = {
        "artifact": str(outputs[rctx.attr.artifact][0]),
        "artifact_label": rctx.attr.artifact_label,
        "dependencies": dependencies,
        "element": element,
        "package_path": "external/" + rctx.name,
        "parents": parents,
        "project": _directory(rctx, rctx.attr.project) + "/project" if rctx.attr.project else "",
        "recording": recording,
        "repository": repository,
        "sources": _directory(rctx, rctx.attr.sources) + "/sources" if rctx.attr.sources else "",
        "stage": stage_of(element) or "",
        "system_libraries": system_libraries,
        "toolchain_copts": SDK_COPTS,
    }
    rctx.file("options.json", json.encode(options))
    run_in_rootfs(
        rctx,
        ["python3", rctx.path(rctx.attr._convert), "options.json", rctx.path(rctx.attr._build_element)],
        binds = [
            path
            for path in [options["artifact"], options["project"], options["sources"], recording] +
                        parents + [d["path"] for d in dependencies.values()]
            if path
        ],
        namespaces = True,
    )
    rctx.delete("options.json")

bst_element = repository_rule(
    implementation = _bst_element_impl,
    attrs = ROOTFS_ATTRS | {
        "artifact": attr.label(mandatory = True, doc = "The target that builds the element."),
        "artifact_label": attr.string(mandatory = True, doc = "The same, for use in BUILD.bazel."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "project": attr.label(doc = "BUILD file of a project_repo(), if sources refer to it."),
        "recording": attr.label(doc = "The target that records how the element gets built, if it has any commands."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if anything is to be downloaded."),
        "_build_element": attr.label(default = "@bonanza_freedesktop_sdk//:build_element.py"),
        "_convert": attr.label(default = "//:convert_element.py"),
    },
)
