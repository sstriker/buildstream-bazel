"""Builds elements with their own commands, without all that is in their sandbox."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "action_environment", "artifact_path", "built_name", "has_downloads", "load_together", "refers_to_project", "source_modules", "sources_name")
load(":introspected_element.bzl", "interface_paths")
load(":names.bzl", "repository_name")

# Types of elements that images.py builds.
_IMAGES = ["collect_integration", "compose", "flatpak_image"]

def _partially_built_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    name = rctx.attr.element_name
    prefix = rctx.name.removesuffix(built_name(name))
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces)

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
    rctx.file("element.json", json.encode(element))

    def build(script, arguments, actual, integration):
        # Those that are in actual are there as built, others as an interface.
        result = rctx.execute(
            python.command + [script] + options + (
                ["--integration=" + ",".join([directory("integration_replay"), str(rctx.path(rctx.attr.integration_plan))] + integration)] if integration != None else []
            ) + arguments + [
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

    # Normally, the first attempt is the only one. The second is for if what is known is out
    # of date. After that it takes less time to wait for everything, like BuildStream does,
    # than to start again each time that a command needs more.
    needed = {dependency: None for dependency in rctx.attr.needed}

    # Integration commands of images are part of these. For others it depends on whether
    # their commands read what these create.
    def is_integration(name):
        return name.startswith("integration:")

    integrates = rctx.attr.integration_plan != None
    learned = {}
    unknown = {dependency: interfaces[dependency] for dependency in rctx.attr.unknown if dependency in interfaces}
    failed = False
    for attempt in range(3):
        if attempt == 2 or failed:
            learned = {name: None for name in needed if is_integration(name)}
            needed, unknown, integrates = {}, interfaces, False
        if unknown:
            rctx.file("interfaces.json", json.encode(unknown))
            script, arguments = directory("find_needed") + "/find_needed.py", ["interfaces.json", "found.json"]
        else:
            script, arguments = driver + "/partial_build.py", []
        integration = [name for name in needed if is_integration(name)] if integrates else None
        result = build(script, arguments, needed | unknown, integration)
        file = rctx.path("artifact/needed.json")
        if result.return_code == 0 and not file.exists:
            break

        # Commands may depend on files that an interface doesn't list, which can't
        # be told from any other failure. So let all elements be built in that case.
        if result.return_code != 0:
            if not integrates and not [d for d in interfaces if d not in needed and d not in unknown]:
                fail("Failed to build {}:\n{}".format(name, result.stderr[-4000:]))
            failed = True
        else:
            needed |= {dependency: None for dependency in json.decode(rctx.read(file))}
        for output in outputs:
            rctx.delete(output)
    if unknown:
        needed |= {dependency: None for dependency in json.decode(rctx.read("found.json"))}

        # The result could differ with an interface that isn't accurate.
        differences = {}
        comparisons = {
            dependency: rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, compared_name(dependency)))).dirname
            for dependency in unknown
        }
        load_together(rctx)
        for dependency, compared in comparisons.items():
            paths = json.decode(rctx.read(compared.get_child("differences.json")))
            if paths:
                differences[dependency] = paths[:3]
        needed |= {dependency: None for dependency in differences}
        rctx.file("differences.json", json.encode(differences))
        outputs.append("differences.json")
        rctx.delete("interfaces.json")
        rctx.delete("found.json")
    needed |= learned
    if unknown or attempt > 0:
        rctx.file("needed.json", json.encode(sorted(needed)))
        outputs.append("needed.json")
    rctx.delete("element.json")
    rctx.file("BUILD.bazel", "exports_files({}, visibility = [\"//visibility:public\"])\n".format(json.encode(outputs)))

partially_built_element = repository_rule(
    implementation = _partially_built_element_impl,
    doc = """Like built_element(), but only gets the elements built that the commands use.

The others are in the sandbox as an element_interface(). If a command reads what that
only has a placeholder for, partial_build.py notices, and the build starts again with
the actual files. The same goes for what integration commands create, such as indexes.
That's costly, so needed.json of the project has the elements that this is known to
happen for, and the programs that create what is needed.

Those that it doesn't tell about get built first, and find_needed.py finds out which of
them are needed. That includes the ones with an interface that isn't accurate. If there
are any, or the build had to start again, the repository has a file needed.json with what
to add. See needed_elements().""",
    attrs = {
        "base": attr.string(mandatory = True, doc = "What the labels of repositories with sources and scripts start with."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "integration_plan": attr.label(doc = "The plan of the integration_plan(), if there is one for the element."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "needed": attr.string_list(doc = "Those of interfaces that are known not to suffice."),
        "unknown": attr.string_list(doc = "Those of interfaces of which it isn't known whether these suffice."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def compared_name(name):
    """Returns the name of the compared_element() of an element."""
    return "compared_" + repository_name(name).removeprefix("bst_")

def _compared_element_impl(rctx):
    name = rctx.attr.element_name
    python = rootfs_python(rctx.path(rctx.attr._enter))
    differences = "[]"
    for path in interface_paths(rctx, rctx.name.removesuffix(compared_name(name)), [name]).values():
        result = rctx.execute(
            python.command + [
                rctx.path(rctx.attr.script),
                path,
                artifact_path(rctx, rctx.attr.artifact),
                str(rctx.path("output.json")),
            ],
            environment = python.environment | {"PYTHONPATH": str(rctx.path(rctx.attr.script).dirname)},
        )
        if result.return_code != 0:
            fail("Failed to compare {}:\n{}".format(name, result.stderr[-4000:]))
        differences = rctx.read("output.json")
        rctx.delete("output.json")
    rctx.file("differences.json", differences)
    rctx.file("BUILD.bazel", "")

compared_element = repository_rule(
    implementation = _compared_element_impl,
    doc = """Which files of an element_interface() aren't as the element installs them, in differences.json.

This builds the element, so partially_built_element() only uses it for those that it lets
be built anyway. See compare.py.""",
    attrs = {
        "artifact": attr.label(mandatory = True, doc = "BUILD file of the artifact()."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "script": attr.label(mandatory = True, doc = "The script compare.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _needed_elements_impl(rctx):
    prefix = rctx.name.removesuffix(rctx.attr.repository)
    result = {"differences": {}, "needed": {}}
    for name in rctx.attr.elements:
        directory = rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, built_name(name)))).dirname
        if directory.get_child("needed.json").exists:
            result["needed"][name] = json.decode(rctx.read(directory.get_child("needed.json")))
        if directory.get_child("differences.json").exists:
            result["differences"] |= json.decode(rctx.read(directory.get_child("differences.json")))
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
