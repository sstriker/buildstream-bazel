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
    actual = {dependency: None for dependency in (rctx.attr.needed if rctx.attr.known else interfaces)}
    rctx.file("element.json", json.encode(element))

    def build(script, arguments):
        # Those that are in actual are there as built, others as an interface.
        result = rctx.execute(
            python.command + [script] + options + arguments + [
                "element.json",
                sources,
                project,
                str(rootfs.dirname),
                here + "/artifact",
            ] + [
                "{}={}".format(
                    dependency,
                    (None if dependency in actual else interfaces.get(dependency)) or artifact_path(rctx, Label(label)),
                )
                for dependency, label in rctx.attr.dependencies.items()
            ],
            environment = python.environment | action_environment(element) | {"PYTHONPATH": ":".join([driver] + modules)},
            # LLVM takes more than an hour.
            timeout = 6 * 3600,
        )

        # The sandbox would become part of the repository.
        rctx.delete("stage")
        return result

    needed = None
    if interfaces and not rctx.attr.known:
        # Finding out what is needed by starting again each time takes far longer
        # than to wait for everything, like BuildStream does.
        rctx.file("interfaces.json", json.encode(interfaces))
        result = build(directory("find_needed") + "/find_needed.py", ["interfaces.json", "needed.json"])
        rctx.delete("interfaces.json")
        if result.return_code != 0:
            fail("Failed to build {}:\n{}".format(name, result.stderr[-4000:]))
        outputs.append("needed.json")
    else:
        # Normally, the first attempt is the only one. The others are for if what is
        # known is out of date. Each may find that more is missing, so rather than to
        # repeat most of a build many times, the last has everything.
        for attempt in range(3):
            result = build(driver + "/partial_build.py", [])
            if result.return_code != 0 and not [d for d in interfaces if d not in actual]:
                fail("Failed to build {}:\n{}".format(name, result.stderr[-4000:]))
            file = rctx.path("artifact/needed.json")
            if result.return_code == 0 and not file.exists:
                break
            if result.return_code == 0 and attempt == 0:
                actual |= {dependency: None for dependency in json.decode(rctx.read(file))}
            else:
                # Commands may depend on files that an interface doesn't list, which
                # can't be told from any other failure. So let all elements be built.
                actual |= {dependency: None for dependency in interfaces}
            needed = sorted(actual)
            for output in outputs:
                rctx.delete(output)
        if needed != None:
            rctx.file("needed.json", json.encode(needed))
            outputs.append("needed.json")
    rctx.delete("element.json")
    rctx.file("BUILD.bazel", "exports_files({}, visibility = [\"//visibility:public\"])\n".format(json.encode(outputs)))

partially_built_element = repository_rule(
    implementation = _partially_built_element_impl,
    doc = """Like built_element(), but only gets the elements built that the commands use.

The others are in the sandbox as an element_interface(). If a command reads what that
only has a placeholder for, partial_build.py notices, and the build starts again with
the actual files. That's costly, so needed.json of the project has the elements that
this is known to happen for.

If it doesn't have the element, everything gets built first. If that's the case, or the
build had to start again, the repository has a file needed.json with what to add. See
needed_elements().""",
    attrs = {
        "base": attr.string(mandatory = True, doc = "What the labels of repositories with sources and scripts start with."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "known": attr.bool(doc = "Whether it is known what is needed."),
        "needed": attr.string_list(doc = "Those of interfaces that are known not to suffice."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _needed_elements_impl(rctx):
    prefix = rctx.name.removesuffix(rctx.attr.repository)
    result = {}
    for name in rctx.attr.elements:
        file = rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, built_name(name)))).dirname.get_child("needed.json")
        if file.exists:
            result[name] = json.decode(rctx.read(file))
    fail("NEEDED<{}>".format(json.encode(result)))

needed_elements = repository_rule(
    implementation = _needed_elements_impl,
    doc = """Tells what to update in needed.json. As clients can't download files, this is by way of an error.

See update_needed.py.""",
    attrs = {
        "elements": attr.string_list(mandatory = True, doc = "Names of elements that have a partially_built_element()."),
        "repository": attr.string(mandatory = True, doc = "The name of this repository, as that of an attribute has a prefix."),
    },
)
