"""Headers of other repositories, found the way an installed project has them."""

load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")

def _repository_includes_impl(ctx):
    return [CcInfo(compilation_context = cc_common.create_compilation_context(
        system_includes = depset([dep.label.workspace_root for dep in ctx.attr.deps if dep.label.workspace_root]),
    ))]

repository_includes = rule(
    implementation = _repository_includes_impl,
    doc = """Searches the roots of the repositories of deps for #include <...> as well.

Bazel only does so for #include "...". CMake makes no difference between them for the
include directory of a project that find_package() finds.
""",
    attrs = {"deps": attr.label_list(providers = [CcInfo])},
    provides = [CcInfo],
)
