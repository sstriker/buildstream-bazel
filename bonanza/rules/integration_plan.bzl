"""Which files integration commands create in the sandbox of an element."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")
load(":introspected_element.bzl", "interface_paths")

def integration_plan_name(repository):
    """Returns the name of the integration_plan(), given that of the bst_element()."""
    return "integration_" + repository.removeprefix("bst_")

def _has_commands(name, elements):
    element = elements[name]

    # Filter elements can pass on the commands of what they filter.
    for _ in range(len(elements)):
        if element["public"]["integration-commands"]:
            return True
        if element["type"] != "filter" or not element["pass-integration"]:
            return False
        element = elements[element["layout"][0][1][0]]
    return False

def runs_integration(element, elements):
    """Returns whether any integration command runs in the sandbox of an element."""
    return any([
        _has_commands(name, elements)
        for location, names in element["layout"]
        if location == "/"
        for name in names
    ])

def _integration_plan_impl(rctx):
    prefix = rctx.name.removesuffix(integration_plan_name(rctx.attr.repository))
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    script = rctx.path(rctx.attr.script)
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces)

    # Like for the elements that use it, programs that commands run may have to be built.
    built = {}
    plan = None
    for _ in range(len(interfaces) + 2):
        rctx.file("options.json", json.encode({
            "element": {"layout": json.decode(rctx.attr.layout)},
            "integration": {
                "actual": [name for name in built if name.startswith("integration:")],
                "tools": str(rctx.path(rctx.attr.tools).dirname),
            },
        }))
        result = rctx.execute(
            python.command + [script, "options.json", str(rootfs.dirname), "output"] + [
                "{}={}".format(name, (None if name in built else interfaces.get(name)) or artifact_path(rctx, Label(label)))
                for name, label in rctx.attr.dependencies.items()
            ],
            environment = python.environment | {"PYTHONPATH": str(script.dirname)},
            timeout = 3600,
        )
        rctx.delete("stage")
        if result.return_code == 2:
            # Going on without a plan would build all elements that use it again.
            fail("Failed to find out what integration commands of {} create:\n{}".format(rctx.name, result.stderr[-4000:]))
        if result.return_code != 0:
            # The build of the element tells whether these commands do work with all
            # elements built.
            # buildifier: disable=print
            print("{} has no plan, so the actual programs run:\n{}".format(rctx.name, result.stderr[-4000:]))
            break
        needed = rctx.path("output/needed.json")
        if not needed.exists:
            plan = rctx.read("output/plan.json")
            break
        built |= {name: None for name in json.decode(rctx.read(needed))}
        rctx.delete("output")
    rctx.delete("options.json")
    rctx.delete("output")
    rctx.file("plan.json", plan or "[]")
    rctx.file("BUILD.bazel", "")

integration_plan = repository_rule(
    implementation = _integration_plan_impl,
    doc = """Which files integration commands create in the sandbox of an element, in plan.json.

This is apart from what uses it, so that an edit of integration-stand-in or one of its
definitions only repeats this, as long as it finds the same. See integration_plan.py.""",
    attrs = {
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "layout": attr.string(mandatory = True, doc = "Which elements are in the sandbox, in the format of resolve.py."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "The script integration_plan.py, in a repository with what it uses."),
        "tools": attr.label(mandatory = True, doc = "BUILD file of the repository with integration-stand-in."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
