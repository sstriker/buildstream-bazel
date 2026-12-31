"""Describes the compilers of freedesktop-sdk to Bazel."""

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

_PREPROCESS = [
    ACTION_NAMES.preprocess_assemble,
    ACTION_NAMES.c_compile,
    ACTION_NAMES.cpp_compile,
    ACTION_NAMES.cpp_header_parsing,
    ACTION_NAMES.linkstamp_compile,
]

_LINK = [
    ACTION_NAMES.cpp_link_executable,
    ACTION_NAMES.cpp_link_dynamic_library,
    ACTION_NAMES.cpp_link_nodeps_dynamic_library,
]

def _flags(name, actions, flags):
    return feature(
        name = name,
        enabled = True,
        flag_sets = [flag_set(actions = actions, flag_groups = [flag_group(flags = flags)])] if flags else [],
    )

def _sdk_cc_config_impl(ctx):
    return cc_common.create_cc_toolchain_config_info(
        ctx = ctx,
        abi_libc_version = "glibc",
        abi_version = "gcc",
        compiler = "gcc",
        features = [
            feature(name = "supports_pic", enabled = True),
            # Unlike the default one, this doesn't have -iquote for the top level
            # directories of projects. Builds don't search these before
            # any other: glibc has more than one version.h. Converted
            # targets have -I flags for all directories that they need.
            feature(
                name = "include_paths",
                enabled = True,
                flag_sets = [flag_set(actions = _PREPROCESS, flag_groups = [
                    flag_group(flags = ["-I%{include_paths}"], iterate_over = "include_paths"),
                    flag_group(flags = ["-isystem", "%{system_include_paths}"], iterate_over = "system_include_paths"),
                ])],
            ),
            # Converted targets disable this one if the element compiles them
            # with other flags.
            _flags("element_copts", _COMPILE, ctx.attr.copts),
            # Declared by default as well, but as the last one.
            feature(
                name = "user_compile_flags",
                enabled = True,
                flag_sets = [flag_set(actions = _COMPILE, flag_groups = [flag_group(
                    expand_if_available = "user_compile_flags",
                    flags = ["%{user_compile_flags}"],
                    iterate_over = "user_compile_flags",
                )])],
            ),
            # Debug information is more than two thirds of what C code compiles
            # to, and more of C++, while nothing uses it. This overrides any -g
            # before it. --features=-no_debug_info keeps debug information.
            _flags("no_debug_info", _COMPILE, ["-g0"]),
            _flags("sdk_linkopts", _LINK, ctx.attr.linkopts),
            # The scripts that create-toolchain creates start this group. It
            # allows libraries to be in any order, and to need each other.
            _flags("library_group", _LINK, ["-Wl,--end-group"]),
        ],
        host_system_name = "local",
        target_cpu = "k8",
        target_libc = "glibc",
        target_system_name = "local",
        tool_paths = [tool_path(name = name, path = path) for name, path in ctx.attr.tool_paths.items()],
        toolchain_identifier = ctx.label.name,
    )

sdk_cc_config = rule(
    implementation = _sdk_cc_config_impl,
    attrs = {
        "copts": attr.string_list(doc = "Flags that elements have in CFLAGS by default."),
        "linkopts": attr.string_list(),
        "tool_paths": attr.string_dict(),
    },
    provides = [CcToolchainConfigInfo],
)
