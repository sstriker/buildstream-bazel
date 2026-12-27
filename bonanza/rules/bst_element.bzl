"""An element of a BuildStream project, converted to Bazel on a worker.

The repository contains the sources of the element, with a BUILD.bazel file for
them. Its targets include:

    everything           all libraries and programs that got converted
    installed_headers    a library with the headers that the element installs

In addition it has the directory conversion, which convert_element.py describes.

If there is a converter for the build system of an element, that tells how to
compile it: see introspected_element(). Otherwise, or if that refuses to convert
it, this uses the recording of its built_element(). That tells which other
elements it uses, of which there are typically far fewer than there are in its
sandbox. Only those have to be converted first.
"""

load("@bonanza_freedesktop_sdk//:stages.bzl", "SDK_COPTS", "STAGES_WITHOUT_LIBC", "is_toolchain", "stage_of")
load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")
load(":introspected_element.bzl", "introspected_name")

def repository_name(element):
    """Returns the name of the repository of an element."""
    name = element.removesuffix(".bst")
    for character in ["/", ":", "+", "."]:
        name = name.replace(character, "_")
    return "bst_" + name

SCRIPTS = "conversion_scripts"

def _scripts_repo_impl(rctx):
    for file in rctx.attr.files:
        path = rctx.path(file)
        rctx.file(path.basename, rctx.read(path))
    rctx.file("BUILD.bazel", "")

scripts_repo = repository_rule(
    implementation = _scripts_repo_impl,
    doc = """Copies of the scripts that convert elements.

Repository rules that run commands depend on all files of the repositories that
they use. Without this, changing any file of these modules would convert all
elements again.""",
    attrs = {
        "files": attr.label_list(default = [
            "//:adjust.py",
            "//:compact.py",
            "//:convert_element.py",
            "//:enter.py",
            "@bonanza_freedesktop_sdk//:build_element.py",
            "@bonanza_freedesktop_sdk//:cargo_vendor.py",
            "@bonanza_freedesktop_sdk//:go_vendor.py",
            "@bonanza_freedesktop_sdk//:namespaces.py",
        ]),
    },
)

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

    built = _directory(rctx, rctx.attr.built)
    scripts = _directory(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, SCRIPTS)))
    recording = built + "/recording" if element["type"] == "build" else ""
    introspection, refusal = "", None
    if rctx.attr.converter:
        introspected = "@@{}{}//:BUILD.bazel".format(prefix, introspected_name(repository))
        introspection = _directory(rctx, Label(introspected)) + "/introspection"
        failure = rctx.path(introspection + "/failure.json")
        if failure.exists:
            introspection, refusal = "", json.decode(rctx.read(failure))
        else:
            recording = ""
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
        "artifact": built + "/artifact",
        "artifact_label": rctx.attr.artifact_label,
        "converter": rctx.attr.converter,
        "dependencies": dependencies,
        "element": element,
        "introspection": introspection,
        "package_path": "external/" + rctx.name,
        "parents": parents,
        "project": _directory(rctx, rctx.attr.project) + "/project" if rctx.attr.project else "",
        "recording": recording,
        "refusal": refusal,
        "repository": repository,
        "sources": _directory(rctx, rctx.attr.sources) + "/sources" if rctx.attr.sources else "",
        "stage": stage_of(element) or "",
        "system_libraries": system_libraries,
        "toolchain_copts": SDK_COPTS,
        "without_libc": stage_of(element) in STAGES_WITHOUT_LIBC,
    }
    rctx.file("options.json", json.encode(options))
    run_in_rootfs(
        rctx,
        ["python3", scripts + "/convert_element.py", "options.json", scripts + "/build_element.py"],
        binds = [
            path
            for path in [scripts, options["artifact"], options["project"], options["sources"], introspection, recording] +
                        parents + [d["path"] for d in dependencies.values()]
            if path
        ],
        scripts = scripts,
    )
    rctx.delete("options.json")

bst_element = repository_rule(
    implementation = _bst_element_impl,
    attrs = ROOTFS_ATTRS | {
        "artifact_label": attr.string(mandatory = True, doc = "The target that is the artifact of the element, for use in BUILD.bazel."),
        "built": attr.label(mandatory = True, doc = "BUILD file of the built_element()."),
        "converter": attr.string(doc = "Name of the converter for its build system, if there is an introspected_element()."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "project": attr.label(doc = "BUILD file of a project_repo(), if sources refer to it."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if anything is to be downloaded."),
    },
)
