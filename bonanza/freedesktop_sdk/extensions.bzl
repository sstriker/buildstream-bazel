"""Module extension that declares @freedesktop_sdk and the sources of its elements."""

load(":repositories.bzl", "element_sources", "elements_repo", "project_repo")

def repository_name(element):
    return "src_" + element.removesuffix(".bst").replace("/", "_").replace(":", "_").replace("+", "x").replace(".", "_")

def _freedesktop_sdk_impl(mctx):
    lock = json.decode(mctx.read(Label("//:elements.json")))
    repositories = {}
    for name, element in lock["elements"].items():
        # Sources that are part of the project itself need no download.
        if [s for s in element["sources"] if "path" not in s or "urls" in s]:
            repository = repository_name(name)
            repositories[name] = repository
            element_sources(name = repository, sources = json.encode(element["sources"]))
    project_repo(name = "project", commit = lock["commit"])
    elements_repo(name = "freedesktop_sdk", lock = "//:elements.json", repositories = repositories)

freedesktop_sdk = module_extension(implementation = _freedesktop_sdk_impl)
