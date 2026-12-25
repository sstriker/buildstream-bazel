"""What elements installed: their headers, and the libraries that did not get converted."""

load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")

def _installed_headers_impl(ctx):
    # Unlike the includes of cc_library(), these must come after the directories
    # of the code that gets compiled, like /usr/include does: elements may have
    # another version of a header that they (or their dependencies) install.
    root = ""
    if ctx.files.hdrs:
        header = ctx.files.hdrs[0].path
        root = header[:header.index(ctx.attr.root + "/")]
    return [
        DefaultInfo(files = depset(ctx.files.hdrs)),
        CcInfo(compilation_context = cc_common.create_compilation_context(
            headers = depset(ctx.files.hdrs),
            system_includes = depset([root + directory for directory in ctx.attr.includes] if root else []),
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
        "artifact": attr.label(
            # Build elements once, no matter what for.
            cfg = config.none(),
            mandatory = True,
            doc = "The bst_element() that the library is from.",
        ),
        "needed": attr.string_list(
            doc = "Other libraries of the element that this one uses. Code may use them directly as well, if it is of a library that got converted to a static one.",
        ),
        "path": attr.string(mandatory = True, doc = "Where the element installs it."),
    },
    provides = [CcInfo],
)
