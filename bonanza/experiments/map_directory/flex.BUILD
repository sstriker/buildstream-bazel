load("@//:element.bzl", "element")

element(
    name = "flex",
    srcs = glob(
        ["**"],
        exclude = [
            "*.bazel",
            "**/* *",
        ],
    ),
    build = "make -C src",
    configure = "chmod +x configure build-aux/* && ./configure --disable-bootstrap --disable-shared --disable-nls && rm -f config.status.lineno",
    configure_srcs = glob([
        "configure",
        "**/*.in",
        "**/Makefile.am",
        "aclocal.m4",
        "build-aux/**",
        "m4/**",
        "po/**",
    ]),
    # The build creates another file from this one. Rules can find that out, but these don't.
    kept = ["src/scan.c"],
    visibility = ["//visibility:public"],
)
