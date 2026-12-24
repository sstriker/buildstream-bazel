"""Module extension that declares the projects to convert."""

load(":cmake_install.bzl", "cmake_install")
load(":cmake_project.bzl", "cmake_project")
load(":converter_tools.bzl", "converter_tools")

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
    tools = str(Label("@converter_tools//:BUILD.bazel"))
    return {
        tools.replace("converter_tools//", name + "_install//"): destination
        for name, destination in tag.prefixes.items()
    }

def _corpus_impl(module_ctx):
    converter_tools(name = "converter_tools")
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
