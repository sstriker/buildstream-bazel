"""Module extensions that declare the projects to convert."""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "element_sources", "project_repo")
load(":bst_element.bzl", "bst_element")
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

_convert = tag_class(attrs = {
    "elements": attr.string_list(
        mandatory = True,
        doc = "Elements to convert, such as components/libpng.bst. Any others that they depend on have to be part of the rootfs.",
    ),
    "lock": attr.label(
        default = "@bonanza_freedesktop_sdk//:elements.json",
        doc = "The project, as written by resolve.py.",
    ),
})

def _repository_name(prefix, element):
    name = element.removesuffix(".bst")
    for character in ["/", ":", "+", "."]:
        name = name.replace(character, "_")
    return prefix + name

def _elements_impl(module_ctx):
    # Like in _prefixes(), form canonical labels.
    project = str(Label("@bst_project//:BUILD.bazel"))

    def label(repository):
        return project.replace("bst_project//", repository + "//")

    for module in module_ctx.modules:
        for tag in module.tags.convert:
            lock = json.decode(module_ctx.read(tag.lock))
            project_repo(name = "bst_project", commit = lock["commit"])
            for name in tag.elements:
                element = lock["elements"][name]
                public = element["public"]
                public |= {key: lock[key][public[key]] for key in ["environment", "split-rules"]}
                attributes = {}
                if [s for s in element["sources"] if "path" not in s or "urls" in s]:
                    sources = _repository_name("src_", name)
                    element_sources(name = sources, sources = json.encode(element["sources"]))
                    attributes["sources"] = label(sources)
                if [s for s in element["sources"] if "path" in s and "urls" not in s]:
                    attributes["project"] = project
                dependencies = {
                    label(_repository_name("bst_", dependency)): None
                    for _, dependencies in element["layout"]
                    for dependency in dependencies
                    if dependency in tag.elements
                }
                repository = _repository_name("bst_", name)
                bst_element(
                    name = repository,
                    dependencies = list(dependencies),
                    element = json.encode(element),
                    repository = repository,
                    **attributes
                )

elements = module_extension(
    implementation = _elements_impl,
    tag_classes = {"convert": _convert},
)
