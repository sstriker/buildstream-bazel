"""Elements of the kind bazel, whose sources have BUILD files of their own."""

load("@rules_pkg//pkg:providers.bzl", "PackageDirsInfo", "PackageFilegroupInfo", "PackageFilesInfo", "PackageSymlinkInfo")
load(":element_actions.bzl", "BstElementInfo")

# What others read when they configure or get converted. They wait for actions that create
# these, unlike for libraries and programs.
_READ_BY_OTHERS = ["cmake", "h", "hh", "hpp", "hxx", "inc", "pc"]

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
