"""Describes the compiler of an image to Bazel."""

load("@rules_cc//cc:action_names.bzl", "ACTION_NAMES")
load("@rules_cc//cc:cc_toolchain_config_lib.bzl", "feature", "flag_group", "flag_set", "tool_path")
load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/toolchains:cc_toolchain_config_info.bzl", "CcToolchainConfigInfo")

_COMPILE = [
    ACTION_NAMES.assemble,
    ACTION_NAMES.preprocess_assemble,
    ACTION_NAMES.c_compile,
    ACTION_NAMES.cpp_compile,
    ACTION_NAMES.cpp_header_parsing,
]

_LINK = [
    ACTION_NAMES.cpp_link_executable,
    ACTION_NAMES.cpp_link_dynamic_library,
    ACTION_NAMES.cpp_link_nodeps_dynamic_library,
]

def _image_cc_config_impl(ctx):
    return cc_common.create_cc_toolchain_config_info(
        ctx = ctx,
        abi_libc_version = "unknown",
        abi_version = "unknown",
        compiler = "gcc",
        cxx_builtin_include_directories = ["/lib", "/opt", "/usr"],
        features = [
            feature(name = "supports_pic", enabled = True),
            # Targets don't have the directory of their repository as an include
            # path: Bazel adds that for includes with quotes. By default, it
            # takes precedence over the include paths that targets do have.
            feature(
                name = "include_paths",
                enabled = True,
                flag_sets = [flag_set(actions = _COMPILE, flag_groups = [
                    flag_group(flags = ["-iquote", "%{include_paths}"], iterate_over = "include_paths"),
                    flag_group(flags = ["-iquote", "%{quote_include_paths}"], iterate_over = "quote_include_paths"),
                    flag_group(flags = ["-I%{include_paths}"], iterate_over = "include_paths"),
                    flag_group(flags = ["-isystem", "%{system_include_paths}"], iterate_over = "system_include_paths"),
                ])],
            ),
            # Bazel also links C++ with the compiler for C.
            feature(
                name = "image_linkopts",
                enabled = True,
                flag_sets = [flag_set(
                    actions = _LINK,
                    flag_groups = [flag_group(flags = ctx.attr.linkopts)],
                )] if ctx.attr.linkopts else [],
            ),
        ],
        host_system_name = "local",
        target_cpu = "k8",
        target_libc = "unknown",
        target_system_name = "local",
        tool_paths = [tool_path(name = name, path = path) for name, path in ctx.attr.tool_paths.items()],
        toolchain_identifier = ctx.label.name,
    )

image_cc_config = rule(
    implementation = _image_cc_config_impl,
    attrs = {
        "linkopts": attr.string_list(),
        "tool_paths": attr.string_dict(),
    },
    provides = [CcToolchainConfigInfo],
)
