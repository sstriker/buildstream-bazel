load(":element.bzl", "element")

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
