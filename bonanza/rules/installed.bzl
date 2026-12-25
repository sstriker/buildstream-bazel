"""Libraries of elements that did not get converted, the way they got installed."""

load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")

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
