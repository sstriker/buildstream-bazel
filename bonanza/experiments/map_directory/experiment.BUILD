load("@rules_cc//cc:defs.bzl", "cc_binary")
load(":element.bzl", "element", "element_library", "groups_flag")

exports_files([
    "element.py",
    "stand-in",
])

# These differ in run_bonanza.sh.
filegroup(
    name = "script",
    srcs = ["element.py"],
    visibility = ["//visibility:public"],
)

filegroup(
    name = "runtime",
    visibility = ["//visibility:public"],
)

groups_flag(
    name = "groups",
    build_setting_default = 0,
    visibility = ["//visibility:public"],
)

element(
    name = "gen",
    srcs = glob(["gen/**"]),
    build = "cd gen && make",
    tools = ["@flex"],
    deps = ["@flex"],
)

element(
    name = "prog",
    srcs = glob(["prog/**"]),
    build = "cd prog && make",
    tools = [":gen"],
)

# An ordinary target, that links to a library of an element.
element_library(
    name = "fl",
    element = "@flex",
    library = "libfl.a",
)

cc_binary(
    name = "ordinary",
    srcs = ["ordinary.c"],
    deps = [":fl"],
)
