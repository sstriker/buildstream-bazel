load("@rules_cc//cc:defs.bzl", "cc_binary")
load(":element.bzl", "element", "element_library")

exports_files([
    "element.py",
    "stand-in",
])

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
