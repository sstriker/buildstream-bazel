"""Converts the integration commands of images."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "artifact_path")
load(":introspected_element.bzl", "interface_paths")

_RUN = """\
#!/bin/sh
# Runs a script on the files of an action.
rootfs="$PWD/{rootfs}"
libraries="$rootfs/root/usr/lib/x86_64-linux-gnu"
PYTHONHOME="$rootfs/root/usr" exec \\
    "$libraries/ld-linux-x86-64.so.2" --library-path "$libraries" "$rootfs/root/usr/bin/python3.12" -B "$PWD/{script}" "$@"
"""

def integrated_name(repository):
    """Returns the name of the integrated_element(), given that of the bst_element()."""
    return "integrated_" + repository.removeprefix("bst_")

def _path(label):
    return "external/{}/{}".format(label.repo_name, label.name)

def _call(rule, **attributes):
    return "{}(\n{})\n".format(rule, "".join([
        "    {} = {},\n".format(name, json.encode(value))
        for name, value in attributes.items()
    ]))

def _integrated_element_impl(rctx):
    prefix = rctx.name.removesuffix(integrated_name(rctx.attr.repository))
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    script = rctx.path(rctx.attr.script)
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces)

    # Programs that commands run other than to create an index need to be built.
    built = {}
    for _ in range(len(interfaces) + 2):
        rctx.file("options.json", json.encode({
            "element": json.decode(rctx.attr.element),
            "integration": {
                "actual": [name for name in built if name.startswith("integration:")],
                "tools": str(rctx.path(rctx.attr.integration).dirname),
            },
        }))
        result = rctx.execute(
            python.command + [script, "options.json", str(rootfs.dirname), "image"] + [
                "{}={}".format(name, (None if name in built else interfaces.get(name)) or artifact_path(rctx, Label(label)))
                for name, label in rctx.attr.dependencies.items()
            ],
            environment = python.environment | {"PYTHONPATH": str(script.dirname)},
            timeout = 3600,
        )
        if result.return_code != 0:
            fail("Failed to convert the integration commands of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
        rctx.delete("stage")
        rctx.delete("result")
        needed = rctx.path("image/needed.json")
        if not needed.exists:
            break
        built |= {name: None for name in json.decode(rctx.read(needed))}
        rctx.delete("image")
    rctx.delete("options.json")
    rctx.file("built.json", json.encode(sorted(built)))

    unsupported = rctx.path("image/unsupported.json")
    if unsupported.exists:
        rctx.file("BUILD.bazel", "\n".join([_call(
            "filegroup",
            name = name,
            srcs = ["image/unsupported.json"],
            visibility = ["//visibility:public"],
        ) for name in ["integrated", "compared"]]))
        return

    common = {
        "run": "run.sh",
        "scripts": [str(rctx.attr._rootfs)] + [
            str(rctx.attr.index.same_package_label(name))
            for name in ["build_element.py", "index.py", "interfaces.py", "namespaces.py", "narrow.py"]
        ],
    }
    rctx.file("run.sh", _RUN.format(
        rootfs = "external/" + rctx.attr._enter.repo_name,
        script = _path(rctx.attr.index),
    ), executable = True)
    artifacts = {name: Label(label).same_package_label("artifact") for name, label in rctx.attr.dependencies.items()}
    targets, names = [], []
    for number, spec in enumerate(json.decode(rctx.read("image/indexes.json"))):
        files = [file for file in spec["files"].values() if "element" in file]
        elements = {name: artifacts[name] for name in spec["elements"] + [file["element"] for file in files]}

        # In the order of the image, as elements can replace files of others.
        spec["elements"] = [name for name in artifacts if name in spec["elements"]]
        spec["artifacts"] = {name: _path(label) for name, label in elements.items()}
        spec["inputs"] = "external/{}/image/inputs".format(rctx.name)
        spec["rootfs"] = "external/" + rctx.attr._enter.repo_name
        rctx.file("index_{}.json".format(number), json.encode_indent(spec))
        names.append("index_{}".format(number))
        targets.append(_call(
            "integration_index",
            name = names[-1],
            elements = [str(label) for label in elements.values()],
            inputs = sorted({"image/inputs/" + file["input"]: None for file in spec["files"].values() if "input" in file}),
            spec = names[-1] + ".json",
            **common
        ))
    created = json.decode(rctx.read("image/image.json"))["files"].values()
    rctx.file("BUILD.bazel", """\
load("@bonanza_rules//:integration_index.bzl", "integration_comparison", "integration_index")

package(default_visibility = ["//visibility:public"])

""" + "\n".join(targets + [
        "# What the commands write.\n" + _call("filegroup", name = "integrated", srcs = names),
        _call(
            "integration_comparison",
            name = "compared",
            artifact = str(rctx.attr.artifact.same_package_label("artifact")),
            created = ["image/created/" + file["created"] for file in created if "created" in file],
            image = "image/image.json",
            indexes = names,
            **common
        ),
    ]))

integrated_element = repository_rule(
    implementation = _integrated_element_impl,
    doc = """The output of the integration commands of an image, from an action for each.

These commands run on interfaces, so elements of an image don't have to be built, except
for those with a program that one of these actions runs, or a library that it loads.
image/image.json has what the image consists of.""",
    attrs = {
        "artifact": attr.label(mandatory = True, doc = "BUILD file of the artifact() of the image, to compare to."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the image."),
        "element": attr.string(mandatory = True, doc = "The image, in the format of resolve.py."),
        "index": attr.label(mandatory = True, doc = "The path of index.py."),
        "integration": attr.label(mandatory = True, doc = "BUILD file of the repository with integration-stand-in."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "The path of integration.py."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
        "_rootfs": attr.label(default = "@ubuntu_rootfs//:rootfs"),
    },
)
