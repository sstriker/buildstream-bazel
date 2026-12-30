"""An element of a BuildStream project, converted to Bazel on a worker.

The repository contains the sources of the element, with a BUILD.bazel file for
them. Its targets include:

    all_converted_targets
                         all libraries and programs that got converted
    installed_headers    a library with the headers that the element installs

In addition it has the directory conversion, which convert_element.py describes.

If there is a converter for the build system of an element, that tells how to
compile it: see introspected_element(). The element doesn't get built if that
also tells what it installs. Otherwise, or if that refuses to convert it, this
uses the recording of its built_element(). That tells which other elements it
uses, of which there are typically far fewer than there are in its sandbox. Only
those have to be converted first.

Filter elements refer to the targets of the element that they filter. That doesn't
have to be built either, if its converter tells what it installs.
"""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "has_downloads", "source_programs")
load("@bonanza_freedesktop_sdk//:sources.bzl", "source_repositories")
load("@bonanza_freedesktop_sdk//:stages.bzl", "SDK_COPTS", "STAGES_WITHOUT_LIBC", "is_toolchain", "stage_of")
load(":in_rootfs.bzl", "ROOTFS_ATTRS", "run_in_rootfs")
load(":introspected_element.bzl", "attempts", "interface_name", "introspection_path")
load(":names.bzl", "repository_name")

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

    scripts = _directory(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, SCRIPTS)))
    introspection, refusal, artifact, recording = "", None, "", ""
    if rctx.attr.converter:
        introspection = str(introspection_path(rctx, prefix, repository, attempts(rctx.attr.converter)))
        failure = rctx.path(introspection + "/failure.json")
        if failure.exists:
            introspection, refusal = "", json.decode(rctx.read(failure))
        elif rctx.path(introspection + "/interface/complete").exists:
            artifact = introspection + "/interface"
    if rctx.attr.filters_interface:
        interface = _directory(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, interface_name(repository)))) + "/interface"
        if rctx.path(interface + "/complete").exists:
            artifact = interface
    if not artifact:
        # This builds the element.
        built = _directory(rctx, rctx.attr.built)
        artifact = built + "/artifact"
        if element["type"] == "build" and not introspection:
            recording = built + "/recording"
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

    # The repository with the sources refers to others.
    programs = [
        _directory(rctx, Label("{}{}//:BUILD.bazel".format(rctx.attr.base, name)))
        for name in source_programs(element)
    ]
    sources = [
        _directory(rctx, Label("{}{}//:BUILD.bazel".format(rctx.attr.base, name)))
        for name in source_repositories(element["sources"])
    ] if has_downloads(element) else []
    options = {
        "artifact": artifact,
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
        "repositories": {name: repository_name(name) for _, names in element["layout"] for name in names},
        "repository": repository,
        "sources": _directory(rctx, rctx.attr.sources) + "/sources" if rctx.attr.sources else "",
        "source_programs": programs,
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
                        parents + programs + sources + [d["path"] for d in dependencies.values()]
            if path
        ],
        scripts = scripts,
    )
    rctx.delete("options.json")

bst_element = repository_rule(
    implementation = _bst_element_impl,
    attrs = ROOTFS_ATTRS | {
        "artifact_label": attr.string(mandatory = True, doc = "The target that is the artifact of the element, for use in BUILD.bazel."),
        "base": attr.string(mandatory = True, doc = "What labels of repositories of the project start with."),
        "built": attr.label(mandatory = True, doc = "BUILD file of the built_element()."),
        "converter": attr.string(doc = "Name of the converter for its build system, if there is an introspected_element()."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "filters_interface": attr.bool(doc = "Whether there is a filtered_interface()."),
        "project": attr.label(doc = "BUILD file of a project_repo(), if sources refer to it."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if anything is to be downloaded."),
    },
)
