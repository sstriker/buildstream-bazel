"""What elements installed: their headers, and the libraries that did not get converted."""

load("@rules_cc//cc:find_cc_toolchain.bzl", "find_cc_toolchain", "use_cc_toolchain")
load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")
load("@rules_cc//cc/common:cc_shared_library_info.bzl", "CcSharedLibraryInfo")

def _installed_headers_impl(ctx):
    # Unlike the includes of cc_library(), these must come after the directories
    # of the code that gets compiled, like /usr/include does: elements may have
    # another version of a header that they (or their dependencies) install.
    # Those that actions create have a different root.
    roots = {
        header.path[:header.path.index(ctx.attr.root + "/")]: None
        for header in ctx.files.hdrs
    }
    return [
        DefaultInfo(files = depset(ctx.files.hdrs)),
        CcInfo(compilation_context = cc_common.create_compilation_context(
            headers = depset(ctx.files.hdrs),
            system_includes = depset([root + directory for directory in ctx.attr.includes for root in roots]),
        )),
    ]

installed_headers = rule(
    implementation = _installed_headers_impl,
    attrs = {
        "hdrs": attr.label_list(allow_files = True),
        "includes": attr.string_list(doc = "Directories to search, relative to the package."),
        "root": attr.string(mandatory = True, doc = "Directory in the package that has all of hdrs."),
    },
    provides = [CcInfo],
)

def _installed_library_impl(ctx):
    artifact = ctx.files.artifact[0]
    return [
        DefaultInfo(files = depset([artifact])),
        CcInfo(linking_context = cc_common.create_linking_context(
            linker_inputs = depset([cc_common.create_linker_input(
                owner = ctx.label,
                additional_inputs = depset([artifact]),
                user_link_flags = depset(
                    [
                        "{}/files/{}".format(artifact.path, library)
                        for library in [ctx.attr.path] + ctx.attr.needed
                    ] +
                    # Linker scripts refer to other libraries by name.
                    ["-L{}/files/{}".format(artifact.path, ctx.attr.path.rpartition("/")[0])],
                ),
            )]),
        )),
    ]

installed_library = rule(
    implementation = _installed_library_impl,
    attrs = {
        "artifact": attr.label(allow_files = True, mandatory = True, doc = "The artifact of the element that the library is from."),
        "needed": attr.string_list(
            doc = "Other libraries of the element that this one uses. Code may use them directly as well, if it is of a library that got converted to a static one.",
        ),
        "path": attr.string(mandatory = True, doc = "Where the element installs it."),
    },
    provides = [CcInfo],
)

def _is_part(owner, label):
    """Whether a library has the objects of another: convert-element-trace has one for each set of flags."""
    return (
        owner.repo_name == label.repo_name and
        owner.package == label.package and
        (owner.name == label.name or owner.name.startswith(label.name + "_objects_"))
    )

def _static_library(ctx, toolchain, target, output):
    """Creates an archive with all that a static library consists of."""
    objects = []
    for linker_input in target[CcInfo].linking_context.linker_inputs.to_list():
        if _is_part(linker_input.owner, target.label):
            for library in linker_input.libraries:
                objects += library.objects or library.pic_objects or []
    arguments = ctx.actions.args()
    arguments.add("rcsD", output)
    arguments.add_all(objects)
    ctx.actions.run(
        arguments = [arguments],
        executable = toolchain.ar_executable,
        inputs = depset(objects, transitive = [toolchain.all_files]),
        mnemonic = "ArchiveInstalled",
        outputs = [output],
    )

def _assembled_artifact_impl(ctx):
    toolchain = find_cc_toolchain(ctx)
    built, stripped = {}, []
    for number, (target, paths) in enumerate(ctx.attr.built.items()):
        paths = paths.split("\n")
        name = "{}.parts/{}/{}".format(ctx.label.name, number, paths[0].rpartition("/")[2])
        is_compiled = CcInfo in target or CcSharedLibraryInfo in target or target[DefaultInfo].files_to_run.executable
        if CcInfo in target and CcSharedLibraryInfo not in target and not target[DefaultInfo].files_to_run.executable:
            file = ctx.actions.declare_file(name + ".unstripped")
            _static_library(ctx, toolchain, target, file)
        else:
            files = target[DefaultInfo].files.to_list()
            if len(files) != 1:
                fail("{} builds {} files instead of one".format(target.label, len(files)))
            file = files[0]
        if is_compiled and not file.is_source:
            output = ctx.actions.declare_file(name)
            ctx.actions.run(
                arguments = ["strip", toolchain.strip_executable, file.path, output.path],
                executable = ctx.executable.program,
                inputs = depset([file], transitive = [toolchain.all_files]),
                mnemonic = "StripInstalled",
                outputs = [output],
            )
            file = output
        stripped.append(file)
        built.update({path: file.path for path in paths})
    list = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(list, json.encode_indent(built))
    artifact = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        arguments = ["assemble", ctx.file.interface.path, list.path, artifact.path],
        executable = ctx.executable.program,
        inputs = [ctx.file.interface, list] + stripped,
        mnemonic = "AssembleArtifact",
        outputs = [artifact],
    )
    return [DefaultInfo(files = depset([artifact]))]

assembled_artifact = rule(
    implementation = _assembled_artifact_impl,
    doc = """All that an element installs, from what the targets of its conversion build.

An edit only repeats this if what one of these builds changes.""",
    attrs = {
        "built": attr.label_keyed_string_dict(allow_files = True, doc = "What builds the files that the interface has placeholders for, with the paths of these, separated by newlines."),
        "interface": attr.label(allow_single_file = True, mandatory = True, doc = "The interface of the element."),
        "program": attr.label(allow_single_file = True, cfg = "exec", executable = True, mandatory = True, doc = "The program assemble-artifact."),
    },
    toolchains = use_cc_toolchain(),
)

def _no_shared_library_impl(ctx):
    linker_input = cc_common.create_linker_input(libraries = depset(), owner = ctx.label)
    return [CcSharedLibraryInfo(dynamic_deps = depset(), exports = [], link_once_static_libs = [], linker_input = linker_input)]

no_shared_library = rule(
    implementation = _no_shared_library_impl,
    doc = """Takes the place of a cc_shared_library() in dynamic_deps, if there is none for a library.

What uses it gets the library from its deps, where it either is a static one, or one that
an element installed.""",
)
