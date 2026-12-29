"""Builds elements with their own commands, without all that is in their sandbox."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "action_environment", "artifact_path", "built_name", "has_downloads", "refers_to_project", "source_modules", "sources_name")
load(":introspected_element.bzl", "interface_paths")

# Types of elements that images.py builds.
_IMAGES = ["collect_integration", "compose", "flatpak_image"]

def _partially_built_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    name = rctx.attr.element_name

    def directory(repository):
        # The repository gets evaluated at this point.
        return str(rctx.path(Label("{}{}//:BUILD.bazel".format(rctx.attr.base, repository))).dirname)

    here = str(rctx.path("."))
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    driver = directory("partial_driver")
    outputs, options = ["artifact"], []
    if element["type"] == "build":
        outputs.append("recording")
        options.append("--record={}/build-tracer,{}/recording".format(directory("tracer"), here))
    modules = [directory(module) for module in source_modules(element)]
    if element["type"] in _IMAGES:
        modules.append(directory("driver_images"))
    sources = directory(sources_name(name)) + "/sources" if has_downloads(element) else "none"
    project = directory("project") + "/project" if refers_to_project(element) else "none"
    interfaces = interface_paths(rctx, rctx.name.removesuffix(built_name(name)), rctx.attr.interfaces)
    rctx.file("element.json", json.encode(element))

    # Each attempt can find more elements of which an interface doesn't suffice.
    for _ in range(len(interfaces) + 1):
        result = rctx.execute(
            python.command + [driver + "/partial_build.py"] + options + [
                "element.json",
                sources,
                project,
                str(rootfs.dirname),
                here + "/artifact",
            ] + [
                "{}={}".format(dependency, interfaces.get(dependency) or artifact_path(rctx, Label(label)))
                for dependency, label in rctx.attr.dependencies.items()
            ],
            environment = python.environment | action_environment(element) | {"PYTHONPATH": ":".join([driver] + modules)},
            # LLVM takes more than an hour.
            timeout = 6 * 3600,
        )
        if result.return_code != 0 and not interfaces:
            fail("Failed to build {}:\n{}".format(name, result.stderr[-4000:]))

        # The sandbox would become part of the repository.
        rctx.delete("stage")
        if result.return_code != 0:
            # Commands may depend on files that an interface doesn't list, which
            # can't be told from any other failure. So let all elements be built.
            interfaces.clear()
        else:
            needed = rctx.path("artifact/needed.json")
            if not needed.exists:
                break
            for dependency in json.decode(rctx.read(needed)):
                interfaces.pop(dependency)
        for output in outputs:
            rctx.delete(output)
    rctx.delete("element.json")
    rctx.file("BUILD.bazel", "exports_files({}, visibility = [\"//visibility:public\"])\n".format(json.encode(outputs)))

partially_built_element = repository_rule(
    implementation = _partially_built_element_impl,
    doc = """Like built_element(), but only gets the elements built that the commands use.

The others are in the sandbox as an element_interface(). See partial_build.py for how
it finds out which ones these are. If the build fails with any of these, it's done
again without them.""",
    attrs = {
        "base": attr.string(mandatory = True, doc = "What the labels of repositories with sources and scripts start with."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
