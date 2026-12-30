"""Repositories for a BuildStream project, its sources and its elements."""

load(":python.bzl", "rootfs_python")

def _build_file(names):
    # These may be directories, so that the files in there don't become targets.
    return """\
exports_files(
    {},
    visibility = ["//visibility:public"],
)
""".format(repr(names))

def _project_repo_impl(rctx):
    rctx.download_and_extract(
        url = "https://gitlab.com/freedesktop-sdk/freedesktop-sdk/-/archive/{0}/freedesktop-sdk-{0}.tar.gz".format(rctx.attr.commit),
        stripPrefix = "freedesktop-sdk-" + rctx.attr.commit,
        output = "project",
    )
    rctx.file("BUILD.bazel", _build_file(["project"]))

project_repo = repository_rule(
    implementation = _project_repo_impl,
    attrs = {"commit": attr.string(mandatory = True)},
)

def _element_sources_impl(rctx):
    rctx.file("sources.json", rctx.attr.sources)
    fetch = rctx.path(rctx.attr._fetch)
    binds = [str(fetch.dirname)]
    for path in ["/etc/hosts", "/etc/resolv.conf", "/etc/ssl/certs"]:
        if rctx.path(path).exists:
            binds.append(path)
    result = rctx.execute(
        [rctx.path(rctx.attr._enter), "python3", fetch, "sources.json", "sources"],
        environment = {"BIND": " ".join(binds)},
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to download the sources of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.file("BUILD.bazel", _build_file(["sources"]))

element_sources = repository_rule(
    implementation = _element_sources_impl,
    attrs = {
        "sources": attr.string(mandatory = True, doc = "The sources, in the format of resolve.py."),
        "_fetch": attr.label(default = "@bonanza_sources//:fetch.py"),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _key(element):
    return element.removesuffix(".bst").replace("/", "_").replace(":", "_").replace("+", "x").replace(".", "_")

def sources_name(element):
    """Returns the name of the repository with the sources of an element."""
    return "src_" + _key(element)

def built_name(element):
    """Returns the name of the repository with the artifact and recording of an element."""
    return "built_" + _key(element)

def artifact_name(element):
    """Returns the name of the repository with only the artifact of an element."""
    return "artifact_" + _key(element)

def lock_elements(lock):
    """Returns the elements in elements.json, by name, including what they have in common."""
    for element in lock["elements"].values():
        public = element["public"]
        public |= {key: lock[key][public[key]] for key in ["environment", "split-rules"]}
    return lock["elements"]

def target_name(element):
    """Returns the target of an element, relative to @freedesktop_sdk."""
    package = element.removesuffix(".bst").replace(":", "/")
    return "//{}:{}".format(package, package.rpartition("/")[2])

def has_downloads(element):
    """Returns whether not all sources of an element are part of the project itself."""
    return bool([s for s in element["sources"] if "path" not in s or "urls" in s])

def refers_to_project(element):
    """Returns whether any sources of an element are part of the project itself."""
    return bool([s for s in element["sources"] if "path" in s and "urls" not in s])

def _selected_files_impl(rctx):
    names = []
    for file in rctx.attr.files:
        path = rctx.path(file)
        rctx.symlink(path, path.basename)
        names.append(path.basename)
    rctx.file("BUILD.bazel", _build_file(names))

selected_files = repository_rule(
    implementation = _selected_files_impl,
    doc = """Files of another repository.

Repository rules that run commands depend on all files of the repositories that
they use. This prevents that changing any file repeats the build of all elements.""",
    attrs = {"files": attr.label_list(mandatory = True)},
)

# Modules of build_element.py for kinds of sources and types of elements.
_MODULES = {
    "cargo2": "cargo_vendor",
    "collect_integration": "images",
    "compose": "images",
    "flatpak_image": "images",
    "go_mod_vendor": "go_vendor",
}

def source_modules(element):
    """Returns repositories with modules that build_element.py needs for an element's sources."""
    return {"driver_" + _MODULES[s["kind"]]: None for s in element["sources"] if s["kind"] in _MODULES}.keys()

def driver_files():
    """Returns repositories of selected_files() that built_element() uses."""
    return {
        "driver": ["//:build_element.py", "//:namespaces.py", "//:record.py"],
        "tracer": ["@converter_tools//:bin/build-tracer"],
    } | {"driver_" + module: ["//:{}.py".format(module)] for module in _MODULES.values()}

def _artifact_impl(rctx):
    # Like those that built_element() uses, this repository is not visible.
    prefix = rctx.name.removesuffix(artifact_name(rctx.attr.element_name))
    built = Label("@@{}{}//:BUILD.bazel".format(prefix, built_name(rctx.attr.element_name)))
    rctx.symlink(rctx.path(built).dirname.get_child("artifact"), "artifact")
    rctx.file("BUILD.bazel", _build_file(["artifact"]))

artifact = repository_rule(
    implementation = _artifact_impl,
    doc = """Refers to the artifact of an element.

Commands of repository rules depend on all files of the repositories that they
use. An element that uses this one through this repository doesn't depend on its
recording, so it isn't built again if just that changes. The files don't get
copied, as Bonanza only loads the directory that the symlink refers to.""",
    attrs = {"element_name": attr.string(mandatory = True, doc = "The name of the element, such as components/libpng.bst.")},
)

def action_environment(element):
    """Returns the variables of an element that also matter to the worker that runs its sandbox.

    The others only get set inside of the sandbox."""
    epoch = element["public"]["environment"].get("SOURCE_DATE_EPOCH")
    return {"SOURCE_DATE_EPOCH": epoch} if epoch else {}

def load_together(rctx):
    """Has Bonanza evaluate all repositories at the same time that rctx.path() refers to so far.

    It does so for those that a command may need. If a rule accesses these one by one, for
    example to tell if a file exists, Bonanza evaluates them one after the other. As these
    in turn depend on others, hardly anything would happen at the same time."""
    rctx.execute(["true"])

def artifact_path(rctx, build_file):
    """Returns the path of an artifact, given the BUILD file of its artifact()."""

    # Commands may run in a sandbox that doesn't have what the symlink of artifact()
    # refers to. Don't use realpath to follow it, as load_together() describes.
    external, _, repository = str(rctx.path(build_file).dirname).rpartition("/")
    extension, plus, name = repository.rpartition("+")
    if not name.startswith("artifact_"):
        fail("{} is not an artifact()".format(repository))
    return "{}/{}{}built_{}/artifact".format(external, extension, plus, name.removeprefix("artifact_"))

def _built_element_impl(rctx):
    element = json.decode(rctx.attr.element)

    # Other repositories are of the same module extension. They are not visible
    # to this module, so form canonical labels.
    prefix = rctx.name.removesuffix(built_name(rctx.attr.element_name))

    def directory(repository):
        # The repository gets evaluated at this point.
        return str(rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, repository))).dirname)

    here = str(rctx.path("."))
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    outputs = ["artifact"]
    options = []
    if element.get("type") == "build":
        outputs.append("recording")
        options.append("--record={}/build-tracer,{}/recording".format(directory("tracer"), here))
    modules = {
        _MODULES[kind]: None
        for kind in [element.get("type")] + [s["kind"] for s in element["sources"]]
        if kind in _MODULES
    }
    rctx.file("element.json", json.encode(element))
    result = rctx.execute(
        python.command + [directory("driver") + "/build_element.py"] + options + [
            "element.json",
            directory(sources_name(rctx.attr.element_name)) + "/sources" if has_downloads(element) else "none",
            directory("project") + "/project" if refers_to_project(element) else "none",
            str(rootfs.dirname),
            here + "/artifact",
        ] + [
            "{}={}".format(name, artifact_path(rctx, Label("@@{}{}//:BUILD.bazel".format(prefix, artifact_name(name)))))
            for _, names in element["layout"]
            for name in names
        ],
        environment = python.environment | action_environment(element) | {
            "PYTHONPATH": ":".join([directory("driver_" + module) for module in modules]),
        },
        # LLVM takes more than an hour.
        timeout = 6 * 3600,
    )
    if result.return_code != 0:
        fail("Failed to build {}:\n{}".format(rctx.attr.element_name, result.stderr[-4000:]))
    rctx.delete("element.json")

    # The sandbox would become part of the repository. Links in it that refer to
    # devices, such as those in the tests of libeconf, make Bonanza fail.
    rctx.delete("stage")
    rctx.file("BUILD.bazel", _build_file(outputs))

built_element = repository_rule(
    implementation = _built_element_impl,
    doc = """Builds an element with its own commands, in the sandbox that BuildStream would use.

The repository has the directory artifact, whose format build_element.py
describes. If the element builds anything, it also has the directory recording,
which record.py describes.

This is a repository rule, as opposed to a target, because the repositories with
converted elements need the recording to know what targets they have.""",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _elements_repo_impl(rctx):
    for name, recorded in rctx.attr.elements.items():
        package, _, target = target_name(name)[2:].partition(":")
        targets = {target: "artifact"} | ({target + ".recording": "recording"} if recorded else {})

        # All elements in a single package would exceed the maximum size of
        # BUILD files.
        rctx.file(package + "/BUILD.bazel", "\n".join(["""\
alias(
    name = "{}",
    actual = "@{}//:{}",
    visibility = ["//visibility:public"],
)
""".format(target, built_name(name), directory) for target, directory in targets.items()]))
    rctx.file("BUILD.bazel", "")

elements_repo = repository_rule(
    implementation = _elements_repo_impl,
    doc = "Refers to artifacts and recordings by the names of the elements.",
    attrs = {
        "elements": attr.string_dict(mandatory = True, doc = "Names of elements, and whether there is a recording of them if not empty."),
    },
)
