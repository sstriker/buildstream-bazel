"""Finds out which compiler an element uses, once something needs to know."""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")
load("@bonanza_freedesktop_sdk//:stages.bzl", "stages")
load(":compilers.bzl", "compiler_name")
load(":introspected_element.bzl", "configure_interface_name", "interface_paths")
load(":names.bzl", "repository_name")

# How many other elements could have the same compiler, but turn out not to, before one
# gets a name of its own.
_ATTEMPTS = 5

def inspected_name(repository):
    """Returns the name of the inspected_compiler(), given that of the bst_element()."""
    return "inspected_" + repository.removeprefix("bst_")

def _inspected_compiler_impl(rctx):
    prefix = rctx.name.removesuffix(inspected_name(rctx.attr.repository))
    rootfs = rctx.path(rctx.attr._enter)
    program = rctx.path(rctx.attr.program)
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces, configure_interface_name)
    rctx.file("element.json", rctx.attr.element)
    built = {}
    for _ in range(len(interfaces) + 1):
        result = rctx.execute(
            [
                program,
                "-tracer",
                program.dirname.get_child("build-tracer"),
                "element.json",
                "none",
                str(rootfs.dirname),
                str(rctx.path("output")),
            ] + [
                "{}={}".format(name, (None if name in built else interfaces.get(name)) or artifact_path(rctx, Label(label)))
                for name, label in rctx.attr.dependencies.items()
            ],
            timeout = 1800,
        )
        rctx.delete("stage")
        if result.return_code != 0:
            fail("Failed to inspect the compiler of {}:\n{}".format(rctx.attr.repository, result.stderr[-4000:]))
        needed = rctx.path("output/needed.json")
        if not needed.exists:
            break
        built |= {name: None for name in json.decode(rctx.read(needed))}
        rctx.delete("output")
    rctx.file("compiler.json", rctx.read("output/files/compiler.json"))
    rctx.delete("output")
    rctx.delete("element.json")
    rctx.file("BUILD.bazel", """exports_files(["compiler.json"], visibility = ["//visibility:public"])\n""")

inspected_compiler = repository_rule(
    implementation = _inspected_compiler_impl,
    doc = """The compiler in the sandbox of an element that its commands use, as compiler.json.

That has what it is, which elements it is from, and which other elements have compilers. See
inspect-compiler. The others in the sandbox can be there as an interface, so this only builds
what the compiler consists of.""",
    attrs = {
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element as inspect-compiler needs it."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "program": attr.label(mandatory = True, doc = "The path of inspect-compiler, which is next to the programs that it uses."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _identity(toolchain):
    """Returns what tells compilers apart, for elements with different sandboxes."""
    return [toolchain.get(key) for key in [
        "family",
        "version",
        "target",
        "options",
        "private",
        "providers",
        "driver_providers",
    ]]

def read_toolchain(rctx, prefix, name):
    """Returns the "toolchain" of the inspected_compiler() of an element, and "others"."""
    directory = rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, inspected_name(repository_name(name))))).dirname
    return json.decode(rctx.read(directory.get_child("compiler.json")))

def _users(indexes, providers):
    """Returns the indexes of elements that have all of the given elements in their sandbox."""
    lists = [indexes.get(name, []) for name in providers]
    shortest = sorted(lists, key = len)[0]
    others = [{index: None for index in indexes} for indexes in lists if indexes != shortest]
    return [index for index in shortest if not [None for other in others if index not in other]]

def _element_compiler_impl(rctx):
    prefix = rctx.name.removesuffix(compiler_name(repository_name(rctx.attr.element_name)))
    own = read_toolchain(rctx, prefix, rctx.attr.element_name)
    toolchain = own["toolchain"]
    result = {"parts": {name: False for name in own["others"]}, "stage": "", "without_libc": False}
    if toolchain:
        # Many of the libraries that a compiler loads aren't specific to it.
        always = toolchain["driver_providers"] + toolchain.get("implicit_providers", [])
        result["parts"] |= {name: name not in always for name in toolchain.get("program_providers", []) + always}
        result["without_libc"] = not toolchain["links"]
        name = rctx.attr.element_name

        # The others precede this element, so none of them needs it.
        sandboxes = json.decode(rctx.read(rctx.path(rctx.attr._sandboxes)))
        for index in _users(sandboxes["indexes"], toolchain["providers"])[:_ATTEMPTS]:
            other = sandboxes["elements"][index]
            if other == rctx.attr.element_name:
                break
            found = read_toolchain(rctx, prefix, other)["toolchain"]
            if found and _identity(found) == _identity(toolchain):
                name = other
                break
        result["stage"] = stages()[name]
    rctx.file("compiler.json", json.encode(result))
    rctx.file("BUILD.bazel", "")

element_compiler = repository_rule(
    implementation = _element_compiler_impl,
    doc = """The name of the compiler that an element uses, and which elements that has, as compiler.json.

The compiler is in the sandbox of all that have the elements which it consists of in theirs.
The first of these in the order of the build gives the name, so that others with the same
compiler use the same toolchain. The functions of stages.bzl use this.""",
    attrs = {
        "element_name": attr.string(mandatory = True, doc = "The name of the element, such as components/libpng.bst."),
        "_sandboxes": attr.label(default = "@bst_settings//:sandboxes.json"),
    },
)
