"""Module extension that declares @freedesktop_sdk and the sources of its elements."""

load(":repositories.bzl", "element_sources", "elements_repo", "has_downloads", "project_repo", "sources_name")

def _freedesktop_sdk_impl(mctx):
    lock = json.decode(mctx.read(Label("//:elements.json")))
    repositories = {}
    for name, element in lock["elements"].items():
        if has_downloads(element):
            repository = sources_name(name)
            repositories[name] = repository
            element_sources(name = repository, sources = json.encode(element["sources"]))
    project_repo(name = "project", commit = lock["commit"])
    elements_repo(name = "freedesktop_sdk", lock = "//:elements.json", repositories = repositories)

freedesktop_sdk = module_extension(implementation = _freedesktop_sdk_impl)
