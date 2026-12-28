"""Asks the build system of an element what it would build."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "action_environment", "artifact_path")
load("@bonanza_freedesktop_sdk//:stages.bzl", "is_toolchain")
load(":names.bzl", "repository_name")
load(":narrowed_sources.bzl", "complete_name", "narrowed_name")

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

def interface_name(repository):
    """Returns the name of the element_interface(), given that of the bst_element()."""
    return "interface_" + repository.removeprefix("bst_")

def has_interface(element):
    """Whether the converter of an element can tell what it installs."""
    return source_converter(element) in ["cmake", "meson", "pyproject"]

def interface_paths(rctx, prefix, names):
    """Returns the paths of the interfaces of elements, by name, for those that have one."""
    result = {}
    for name in names:
        repository = Label("@@{}{}//:BUILD.bazel".format(prefix, interface_name(repository_name(name))))
        interface = rctx.path(repository).dirname.get_child("interface")
        if interface.exists:
            result[name] = str(interface.realpath)
    return result

def _element_interface_impl(rctx):
    prefix = rctx.name.removesuffix(interface_name(rctx.attr.repository))
    introspected = Label("@@{}{}//:BUILD.bazel".format(prefix, introspected_name(rctx.attr.repository)))
    interface = rctx.path(introspected).dirname.get_child("introspection").get_child("interface")
    if interface.exists:
        rctx.symlink(interface, "interface")
    rctx.file("BUILD.bazel", """exports_files(["interface"], visibility = ["//visibility:public"])\n""" if interface.exists else "")

element_interface = repository_rule(
    implementation = _element_interface_impl,
    doc = """What an element installs, with placeholders for what needs to be built.

It is empty if the converter doesn't know. Like with artifact(), elements that use this
one don't depend on anything else that its introspected_element() has.""",
    attrs = {"repository": attr.string(mandatory = True, doc = "Name of the bst_element().")},
)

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

    # Elements that use this one, or are used by it, have the same prefix.
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces)

    # Interfaces suffice for most elements. If one doesn't, this gets its
    # artifact, which builds it. Each attempt can find more of these.
    names = {name: None for _, names in element["layout"] for name in names}

    # Some projects read their own code while they build. These get all of it.
    has_code = False
    for _ in range(len(interfaces) + 2):
        sources = Label("@@{}{}//:BUILD.bazel".format(
            prefix,
            (complete_name if has_code else narrowed_name)(rctx.attr.repository),
        ))
        _introspect(rctx, python, scripts, sources, rootfs, here, action_environment(element), {
            name: interfaces.get(name) or artifact_path(rctx, Label(rctx.attr.dependencies[name]))
            for name in names
        })
        needed = rctx.path("introspection/needed.json")
        if needed.exists:
            for name in json.decode(rctx.read(needed)):
                interfaces.pop(name)
        elif rctx.path("introspection/failure.json").exists and not has_code:
            has_code = True
        else:
            break
        rctx.delete("introspection")
    rctx.delete("options.json")
    rctx.file("BUILD.bazel", "")

def _introspect(rctx, python, scripts, sources, rootfs, here, environment, artifacts):
    result = rctx.execute(
        python.command + [
            scripts + "/introspect.py",
            rctx.path(rctx.attr.converter),
            "options.json",
            str(rctx.path(sources).dirname) + "/narrowed",
            str(rootfs.dirname),
            here + "/introspection",
        ] + [
            "{}={}".format(name, path)
            for name, path in artifacts.items()
        ],
        environment = python.environment | environment | {
            "PYTHONPATH": scripts,
        },
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to convert {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.delete("stage")

introspected_element = repository_rule(
    implementation = _introspected_element_impl,
    doc = """What the converter for the build system of an element writes, in the directory introspection.

The format is that of introspect.py. This only uses the narrowed_sources() of the
element, unless the converter fails with these, and the interfaces of its
dependencies, or artifacts of those for which these don't suffice.""",
    attrs = {
        "converter": attr.label(mandatory = True, doc = "The converter, such as convert-element-cargo."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "Repository with introspect.py and what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
