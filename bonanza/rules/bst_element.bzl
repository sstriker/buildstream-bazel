"""An element of a BuildStream project, converted to Bazel on a worker.

The repository contains the sources of the element, with a BUILD.bazel file for
them. Its targets include:

    all_converted_targets
                         all libraries and programs that got converted
    artifact             all that the element installs. If the conversion can tell what
                         builds each file, it consists of the output of these targets
    installed_headers    a library with the headers that the element installs

In addition it has the directory conversion, which cmd/convert-element describes.

If there is a converter for the build system of an element, that tells how to
compile it: see introspected_element(). The element doesn't get built if that
also tells what it installs. Otherwise, or if that refuses to convert it, this
uses the recording of its built_element(). That tells which other elements it
uses, of which there are typically far fewer than there are in its sandbox. Only
those have to be converted first.

Filter elements refer to the targets of the element that they filter. That doesn't
have to be built either, if its converter tells what it installs.
"""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "source_programs")
load("@bonanza_freedesktop_sdk//:sources.bzl", "source_directories")
load("@bonanza_freedesktop_sdk//:stages.bzl", "is_toolchain")
load("@bst_settings//:settings.bzl", "COMMON_COPTS")
load(":compilers.bzl", "read_compiler")
load(":introspected_element.bzl", "attempts", "interface_name", "introspection_path")
load(":names.bzl", "repository_name")

def _directory(rctx, label):
    # The repository of the label gets evaluated at this point.
    return str(rctx.path(label).dirname)

def _bst_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    repository = repository_name(rctx.attr.element_name)

    # Repositories of other elements are of the same module extension.
    prefix = rctx.name.removesuffix(repository)
    compiler = {"parts": {}, "stage": "", "without_libc": False}
    if element["type"] == "build":
        compiler = read_compiler(rctx, prefix, repository)

    def package_path(name):
        # Commands get executed in the parent directory of external/.
        return "external/{}{}".format(prefix, repository_name(name))

    def directory(name):
        return _directory(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, repository_name(name))))

    introspection, refusal, artifact, recording, interface_label = "", None, "", "", ""
    if rctx.attr.converter:
        introspection = str(introspection_path(rctx, prefix, repository, attempts(rctx.attr.converter)))
        failure = rctx.path(introspection + "/failure.json")
        complete = rctx.path(introspection + "/interface/complete")
        interface = introspection + "/interface"
        if failure.exists:
            introspection, refusal = "", json.decode(rctx.read(failure))

        # A stored_description() has that in any case.
        if complete.exists:
            artifact = interface
            interface_label = "@@{}{}//:interface".format(prefix, interface_name(repository))
    if rctx.attr.filters_interface:
        interface = _directory(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, interface_name(repository)))) + "/interface"
        if rctx.path(interface + "/complete").exists:
            artifact = interface
            interface_label = "@@{}{}//:interface".format(prefix, interface_name(repository))
    if not artifact:
        # This builds the element.
        built = _directory(rctx, rctx.attr.built)
        artifact = built + "/artifact"
        if element["type"] == "build" and not introspection and not rctx.attr.described:
            recording = built + "/recording"
    dependencies, system_libraries = {}, []
    if recording:
        reads = json.decode(rctx.read(recording + "/reads.json"))
        for name, files in reads.items():
            if is_toolchain(compiler, name, files):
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

    programs = [
        _directory(rctx, Label("{}{}//:BUILD.bazel".format(rctx.attr.base, name)))
        for name in source_programs(element)
    ]
    sources = source_directories(rctx, rctx.attr.base, element["sources"])
    options = {
        "artifact": artifact,
        "artifact_label": rctx.attr.artifact_label,
        "assembling_program": str(rctx.attr.assembling_program),
        "converter": rctx.attr.converter,
        "dependencies": dependencies,
        "element": element,
        "interface_label": interface_label,
        "introspection": introspection,
        "package_path": "external/" + rctx.name,
        "parents": parents,
        "recording": recording,
        "refusal": refusal,
        "repositories": {name: repository_name(name) for _, names in element["layout"] for name in names},
        "repository": repository,
        "sources": _directory(rctx, rctx.attr.sources) + "/sources" if rctx.attr.sources else "",
        "source_programs": programs,
        "stage": compiler["stage"],
        "system_libraries": system_libraries,
        "toolchain_copts": COMMON_COPTS,
        "without_libc": compiler["without_libc"],
    }

    # The sources get added here, and could have any other name.
    rctx.file("conversion/options.json", json.encode(options))
    result = rctx.execute(
        [
            rctx.path(rctx.attr.program),
            "conversion/options.json",
            str(rctx.path(rctx.attr._enter).dirname),
        ] + ([rctx.path(rctx.attr.trace_converter)] if recording else []),
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to convert {}:\n{}".format(rctx.attr.element_name, result.stderr[-4000:]))
    rctx.delete("conversion/options.json")

bst_element = repository_rule(
    implementation = _bst_element_impl,
    attrs = {
        "artifact_label": attr.string(mandatory = True, doc = "The target that is the artifact of the element, for use in BUILD.bazel."),
        "assembling_program": attr.label(mandatory = True, doc = "The program assemble-artifact, for use in BUILD.bazel."),
        "base": attr.string(mandatory = True, doc = "What labels of repositories of the project start with."),
        "built": attr.label(mandatory = True, doc = "BUILD file of the built_element()."),
        "converter": attr.string(doc = "Name of the converter for its build system, if there is an introspected_element()."),
        "described": attr.bool(doc = "Whether there is a stored_description()."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "filters_interface": attr.bool(doc = "Whether there is a filtered_interface()."),
        "program": attr.label(mandatory = True, doc = "The program convert-element."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if there are any."),
        "trace_converter": attr.label(mandatory = True, doc = "The program convert-element-trace, for recordings."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
