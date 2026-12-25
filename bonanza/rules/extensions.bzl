"""Module extensions that declare the projects to convert."""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "has_downloads", "refers_to_project", "sources_name")
load("@bonanza_freedesktop_sdk//:stages.bzl", "compiler_layout", "has_libc", "stage_of")
load(":bst_element.bzl", "bst_element", "repository_name")
load(":cmake_install.bzl", "cmake_install")
load(":cmake_project.bzl", "cmake_project")
load(":sdk_toolchain.bzl", "sdk_toolchain")

_ARCHIVE_ATTRS = {
    "name": attr.string(mandatory = True),
    "prefixes": attr.string_dict(
        doc = "Names of install() tags, and the directories to provide them at.",
    ),
    "sha256": attr.string(mandatory = True),
    "strip_prefix": attr.string(),
    "url": attr.string(mandatory = True),
}

_install = tag_class(attrs = _ARCHIVE_ATTRS | {
    "build": attr.bool(default = True),
    "defines": attr.string_list(),
    "destination": attr.string(mandatory = True),
})

_project = tag_class(attrs = _ARCHIVE_ATTRS | {
    "convert_flags": attr.string_list(),
    "delete": attr.string_list(),
    "extra_archives": attr.string_list_dict(),
    "imports_manifest": attr.label(),
    "install_export": attr.bool(default = True),
    "prune_subdirs": attr.string_list(),
    "quote_includes": attr.string_list(),
    "replace_labels": attr.string_dict(),
    "source_subdir": attr.string(),
    "split_packages": attr.bool(default = True),
})

def _prefixes(tag):
    # Repos of this extension are not visible to the module that declares it,
    # so form canonical labels.
    marker = str(Label("@corpus_marker//:BUILD.bazel"))
    return {
        marker.replace("corpus_marker//", name + "_install//"): destination
        for name, destination in tag.prefixes.items()
    }

def _corpus_impl(module_ctx):
    for module in module_ctx.modules:
        for tag in module.tags.install:
            cmake_install(
                name = tag.name + "_install",
                build = tag.build,
                defines = tag.defines,
                destination = tag.destination,
                prefixes = _prefixes(tag),
                sha256 = tag.sha256,
                strip_prefix = tag.strip_prefix,
                url = tag.url,
            )
        for tag in module.tags.project:
            cmake_project(
                name = "corpus_" + tag.name.replace("-", "_"),
                convert_flags = tag.convert_flags,
                delete = tag.delete,
                element = tag.name,
                extra_archives = tag.extra_archives,
                imports_manifest = tag.imports_manifest,
                install_export = tag.install_export,
                prefixes = _prefixes(tag),
                prune_subdirs = tag.prune_subdirs,
                quote_includes = tag.quote_includes,
                replace_labels = tag.replace_labels,
                sha256 = tag.sha256,
                source_subdir = tag.source_subdir,
                split_packages = tag.split_packages,
                strip_prefix = tag.strip_prefix,
                url = tag.url,
            )

corpus = module_extension(
    implementation = _corpus_impl,
    tag_classes = {
        "install": _install,
        "project": _project,
    },
)

def _elements_hub_impl(rctx):
    rctx.file("BUILD.bazel", "")
    for name, repository in rctx.attr.repositories.items():
        package = name.removesuffix(".bst").replace(":", "/")
        rctx.file(package + "/BUILD.bazel", """\
alias(
    name = "{}",
    actual = "@{}//:everything",
    visibility = ["//visibility:public"],
)
""".format(package.rpartition("/")[2], repository))

_elements_hub = repository_rule(
    implementation = _elements_hub_impl,
    attrs = {"repositories": attr.string_dict()},
)

def _elements_impl(module_ctx):
    # Repos of other extensions are not visible under their own names, so form
    # canonical labels.
    sdk = str(Label("@freedesktop_sdk//:BUILD.bazel"))
    base = sdk.removesuffix("freedesktop_sdk//:BUILD.bazel")
    lock = json.decode(module_ctx.read(Label("@bonanza_freedesktop_sdk//:elements.json")))
    elements = {name: element for name, element in lock["elements"].items() if element.get("type")}
    for name, element in elements.items():
        public = element["public"]
        public |= {key: lock[key][public[key]] for key in ["environment", "split-rules"]}
        package = name.removesuffix(".bst").replace(":", "/")
        target = "//{}:{}".format(package, package.rpartition("/")[2])
        attributes = {}
        if element["type"] == "build":
            attributes["recording"] = sdk.replace("//:BUILD.bazel", target + ".recording")
            if has_downloads(element):
                attributes["sources"] = "{}{}//:BUILD.bazel".format(base, sources_name(name))
            if refers_to_project(element):
                attributes["project"] = base + "project//:BUILD.bazel"
        bst_element(
            name = repository_name(name),
            artifact = sdk.replace("//:BUILD.bazel", target),
            artifact_label = "@freedesktop_sdk" + target,
            element = json.encode(element),
            element_name = name,
            **attributes
        )
    stages = {}
    for element in elements.values():
        stage = stage_of(element)
        if stage and element["type"] == "build":
            layout = compiler_layout(element)
            if stage not in stages and has_libc(stage, layout):
                stages[stage] = layout
    for stage, layout in stages.items():
        sdk_toolchain(
            name = "sdk_toolchain_" + stage,
            artifacts = {
                name: sdk.replace("//:BUILD.bazel", "//{}:{}".format(package, package.rpartition("/")[2]))
                for _, names in layout
                for name in names
                for package in [name.removesuffix(".bst").replace(":", "/")]
            },
            layout = json.encode(layout),
            stage = stage,
        )
    _elements_hub(
        name = "converted_sdk",
        repositories = {name: repository_name(name) for name in elements},
    )

elements = module_extension(
    doc = "Declares repositories for all elements of freedesktop-sdk, and @converted_sdk to refer to all of them.",
    implementation = _elements_impl,
)
