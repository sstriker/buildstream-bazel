"""Elements of the kind bazel, whose sources have BUILD files of their own."""

load("@rules_pkg//pkg:providers.bzl", "PackageDirsInfo", "PackageFilegroupInfo", "PackageFilesInfo", "PackageSymlinkInfo")
load(":element_actions.bzl", "BstElementInfo")

# What others read when they configure or get converted. They wait for actions that create
# these, unlike for libraries and programs.
_READ_BY_OTHERS = ["cmake", "h", "hh", "hpp", "hxx", "inc", "pc"]

def authored_name(repository):
    """Returns the name of the authored_sources(), given that of the bst_element()."""
    return "authored_" + repository.removeprefix("bst_")

def _authored_sources_impl(rctx):
    options = []
    for module in rctx.attr.modules:
        options += ["-source-programs", str(rctx.path(module).dirname)]
    rctx.file("options.json", json.encode({"element": json.decode(rctx.attr.element), "keep_code": True}))
    if rctx.attr.sources and hasattr(rctx, "watch_tree"):
        # Bonanza does so for all that commands can access.
        rctx.watch_tree(rctx.path(rctx.attr.sources).dirname)
    enter = rctx.path(rctx.attr._enter)
    for command in [
        [rctx.path(rctx.attr.program)] + options + [
            "options.json",
            str(rctx.path(rctx.attr.sources).dirname) + "/sources" if rctx.attr.sources else "none",
            str(enter.dirname),
            str(rctx.path(".")) + "/staged",
        ],
        [enter, "sh", "-c", "find staged/tree -mindepth 1 -maxdepth 1 -exec mv -t . {} + && rm -rf options.json staged"],
    ]:
        result = rctx.execute(command, environment = rctx.attr.environment, timeout = 3600)
        if result.return_code != 0:
            fail("Failed to stage the sources of {}:\n{}".format(rctx.attr.element_name, result.stderr[-4000:]))
    if not rctx.path("BUILD.bazel").exists and not rctx.path("BUILD").exists:
        fail("{} is of the kind bazel, but its sources have no BUILD.bazel".format(rctx.attr.element_name))

authored_sources = repository_rule(
    implementation = _authored_sources_impl,
    doc = """The sources of an element that has BUILD files, as a repository.

These can load rules of the modules that bonanza_rules depends on, such as rules_cc and
rules_pkg, and refer to other elements in @action_sdk.""",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "environment": attr.string_dict(doc = "The action_environment() of the element."),
        "modules": attr.label_list(doc = "Repositories with programs that stage the sources."),
        "program": attr.label(mandatory = True, doc = "The program narrow-sources."),
        "sources": attr.label(doc = "BUILD file of an element_sources(), if there are any."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _installed(target):
    """Returns the providers of rules_pkg that a target has or consists of."""
    files, directories, links = [], [], []
    if PackageFilegroupInfo in target:
        group = target[PackageFilegroupInfo]
        files += [info for info, _ in group.pkg_files]
        directories += [info for info, _ in group.pkg_dirs]
        links += [info for info, _ in group.pkg_symlinks]
    if PackageFilesInfo in target:
        files.append(target[PackageFilesInfo])
    if PackageDirsInfo in target:
        directories.append(target[PackageDirsInfo])
    if PackageSymlinkInfo in target:
        links.append(target[PackageSymlinkInfo])
    return files, directories, links

def _authored_element_impl(ctx):
    name = ctx.label.name
    files, directories, links = _installed(ctx.attr.installed)
    if not files and not directories and not links:
        fail("{} doesn't tell what {} installs. It has to be a target like pkg_files() or pkg_filegroup() of rules_pkg.".format(ctx.attr.installed.label, ctx.attr.element_name))
    described, built, known = {}, {}, []
    for info in files:
        for destination, file in info.dest_src_map.items():
            path = destination.removeprefix("/")
            if path in described:
                fail("{} installs {} more than once".format(ctx.attr.element_name, path))
            is_known = file.is_source or file.extension in _READ_BY_OTHERS
            if is_known:
                known.append(file)
            else:
                built[path] = file
            described[path] = {"mode": info.attributes.get("mode") or "", "source": file.path if is_known else ""}

    def write(kind, value):
        file = ctx.actions.declare_file("{}/{}.json".format(name, kind))
        ctx.actions.write(file, json.encode(value))
        return file

    def assemble(kind, arguments, inputs):
        output = ctx.actions.declare_directory("{}/{}".format(name, kind))
        ctx.actions.run(
            mnemonic = "Assemble",
            arguments = arguments + [output.path],
            executable = ctx.file._assemble,
            inputs = inputs,
            outputs = [output],
            progress_message = "Assemble {} of {}".format(kind, ctx.attr.element_name),
        )
        return output

    installed = write("installed", {
        "directories": [directory for info in directories for directory in info.dirs],
        "files": described,
        "links": {info.destination: info.target for info in links},
        "public": json.decode(ctx.attr.element)["public"],
    })
    interface = assemble("interface", ["describe", installed.path], [installed] + known)
    paths = write("files", {path: file.path for path, file in built.items()})
    artifact = assemble("artifact", ["assemble", interface.path, paths.path], [interface, paths] + built.values())
    return [
        DefaultInfo(files = depset([artifact])),
        BstElementInfo(artifact = artifact, attempts = None, configured = [], interface = interface, steps = None, times = []),
    ]

authored_element = rule(
    implementation = _authored_element_impl,
    doc = """An element whose sources have a BUILD file that tells how to build it.

Nothing gets converted. Others get its interface, so only wait for what it compiles if they
need that.""",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The element without its sources, in the format of resolve.py."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "installed": attr.label(mandatory = True, doc = "The target of its BUILD file that tells where files get installed, with providers of rules_pkg."),
        "_assemble": attr.label(cfg = "exec", default = "@converter_tools//:bin/assemble-artifact", allow_single_file = True),
    },
)

def authored_build_file(name, element, repository):
    """Returns the BUILD file of an element for action_elements().

    Args:
      name: The name of the element.
      element: The element, in the format of resolve.py.
      repository: The canonical name of its authored_sources(), as part of a label.
    """
    target = name.removesuffix(".bst").replace(":", "/").rpartition("/")[2]
    return """load("@bonanza_rules//:authored_element.bzl", "authored_element")

authored_element(
    name = {name},
    element = {element},
    element_name = {element_name},
    installed = {installed},
    visibility = ["//visibility:public"],
)
""".format(
        name = repr(target),
        element = repr(json.encode({key: value for key, value in element.items() if key != "sources"})),
        element_name = repr(name),
        installed = repr("{}//:{}".format(repository, target)),
    )
