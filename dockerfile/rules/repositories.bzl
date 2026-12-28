"""What needs to exist before a project that an image consists of can be converted."""

_TOOL = Label("@dockerfile_tools//:bin/image-tool")

def _path(rctx, label):
    """Returns the path of a file, and has the rule run again if that changes."""
    path = rctx.path(label)
    rctx.watch(path)
    return path

def _image(rctx, operation, options):
    """Runs image-tool."""
    rctx.file("options.json", json.encode(options))
    result = rctx.execute([_path(rctx, _TOOL), operation, "options.json"], timeout = 3600)
    if result.return_code != 0:
        fail("{}: {}".format(rctx.name, result.stderr))
    rctx.delete("options.json")

def _wait(downloads):
    for download in downloads:
        download.wait()

def _paths(rctx, labels):
    return [str(_path(rctx, label)) for label in labels]

def _image_base_impl(rctx):
    auth = {}
    urls = ["{}/v2/{}/blobs/{}".format(rctx.attr.registry, rctx.attr.repository, d) for d in rctx.attr.layers]
    if rctx.attr.token:
        rctx.download(rctx.attr.token, "token.json")
        response = json.decode(rctx.read("token.json"))
        rctx.delete("token.json")
        token = response.get("token") or response["access_token"]
        auth = {url: {"password": token, "pattern": "Bearer <password>", "type": "pattern"} for url in urls}
    _wait([
        rctx.download(urls[i], "layer_{}.tar".format(i), sha256 = digest.removeprefix("sha256:"), auth = auth, block = False)
        for i, digest in enumerate(rctx.attr.layers)
    ])
    rctx.file("BUILD.bazel", "exports_files(glob([\"*.tar\"]), visibility = [\"//visibility:public\"])\n")

image_base = repository_rule(
    implementation = _image_base_impl,
    doc = "The layers of an image in a registry.",
    attrs = {
        "layers": attr.string_list(doc = "Their digests."),
        "registry": attr.string(),
        "repository": attr.string(),
        "token": attr.string(doc = "URL that provides anonymous access."),
    },
)

def _image_packages_impl(rctx):
    _wait([
        rctx.download(url, "packages/" + url.rpartition("/")[2].replace("%", "_"), sha256 = sha256, block = False)
        for url, sha256 in rctx.attr.files.items()
    ])
    rctx.file("BUILD.bazel", """\
filegroup(
    name = "packages",
    srcs = glob(["packages/*"], allow_empty = True),
    visibility = ["//visibility:public"],
)
""")

image_packages = repository_rule(
    implementation = _image_packages_impl,
    doc = "Packages of a distribution, by URL.",
    attrs = {"files": attr.string_dict(doc = "The SHA-256 digests by URL.")},
)

def _packages(rctx):
    directory = _path(rctx, rctx.attr.packages).dirname.get_child("packages")
    return [str(p) for p in directory.readdir()] if directory.exists else []

def _image_layer_impl(rctx):
    options = json.decode(rctx.attr.options)
    sources = _paths(rctx, rctx.attr.source_layers)
    options["sources"] = {
        name: [sources[i] for i in indices]
        for name, indices in options.get("sources", {}).items()
    }
    _image(rctx, rctx.attr.operation, options | {
        "layers": _paths(rctx, rctx.attr.layers),
        "output": "layer.tar",
        "packages": _packages(rctx) if rctx.attr.packages else None,
    })
    rctx.file("BUILD.bazel", "exports_files([\"layer.tar\"], visibility = [\"//visibility:public\"])\n")

image_layer = repository_rule(
    implementation = _image_layer_impl,
    doc = "The layer of an instruction that a project needs in order to be converted.",
    attrs = {
        "layers": attr.label_list(),
        "operation": attr.string(),
        "options": attr.string(),
        "packages": attr.label(),
        "source_layers": attr.label_list(),
    },
)

def _context(rctx):
    """Returns the directory with the build context, which can have the Dockerfile in a subdirectory."""
    directory = rctx.path(rctx.attr.dockerfile).dirname
    for _ in range(rctx.attr.dockerfile.name.count("/")):
        directory = directory.dirname
    return directory

def _image_context_impl(rctx):
    directory = _context(rctx)
    rctx.watch_tree(directory)
    _image(rctx, "context", {
        "context": str(directory),
        "exclude": rctx.attr.exclude,
        "output": ".",
    })
    rctx.file("BUILD.bazel", "exports_files(glob([\"*.tar\"]), visibility = [\"//visibility:public\"])\n")

image_context = repository_rule(
    implementation = _image_context_impl,
    doc = """The build context, with and without the content of source files.

Conversions use the latter, so that these don't repeat for each edit.""",
    attrs = {
        "dockerfile": attr.label(),
        "exclude": attr.string_list(),
    },
)

_TOOLS = ["ar", "cpp", "dwp", "gcc", "gcov", "ld", "nm", "objcopy", "objdump", "strip"]

_ENVIRONMENT = """\
load("{cc_config}", "image_cc_config")
load("{cc_toolchain}", "cc_toolchain")

filegroup(
    name = "files",
    srcs = glob(["tools/*"]) + ["environment.json", "image-tool", "links.json", "rootfs"],
)

image_cc_config(
    name = "config",
    linkopts = {linkopts},
    tool_paths = {tool_paths},
)

cc_toolchain(
    name = "compiler",
    all_files = ":files",
    ar_files = ":files",
    as_files = ":files",
    compiler_files = ":files",
    dwp_files = ":files",
    linker_files = ":files",
    objcopy_files = ":files",
    strip_files = ":files",
    supports_param_files = True,
    toolchain_config = ":config",
)

toolchain(
    name = "toolchain",
    toolchain = ":compiler",
    toolchain_type = "{toolchain_type}",
    visibility = ["//visibility:public"],
)
"""

def _image_environment_impl(rctx):
    _image(rctx, "rootfs", {
        "layers": _paths(rctx, rctx.attr.layers),
        "links": "links.json",
        "output": "rootfs",
    })
    rctx.file("environment.json", json.encode(rctx.attr.env))
    rctx.symlink(_path(rctx, _TOOL), "image-tool")
    for name in _TOOLS:
        # Bazel links C++ with the compiler for C as well.
        rctx.file("tools/" + name, """\
#!/bin/sh
directory="$(dirname "$0")/.."
exec "$directory/image-tool" compiler "$directory/rootfs" %s "$@"
""" % name, executable = True)
    linkopts = []
    if rctx.path("rootfs/usr/bin/g++").exists:
        linkopts = ["-Wl,--push-state,--as-needed", "-lstdc++", "-lm", "-Wl,--pop-state"]
    rctx.file("BUILD.bazel", _ENVIRONMENT.format(
        cc_config = Label("//:cc_config.bzl"),
        cc_toolchain = Label("@rules_cc//cc/toolchains:cc_toolchain.bzl"),
        linkopts = repr(linkopts),
        tool_paths = repr({name: "tools/" + name for name in _TOOLS}),
        toolchain_type = Label("@rules_cc//cc:toolchain_type"),
    ))

image_environment = repository_rule(
    implementation = _image_environment_impl,
    doc = "The file system that a project gets compiled in, with a toolchain that uses its compiler.",
    attrs = {
        "env": attr.string_list(),
        "layers": attr.label_list(),
    },
)

_REFUSED = """\
# This project couldn't be converted:
#
#     {code}: {message}
alias(
    name = "layer",
    actual = "{whole}",
    visibility = ["//visibility:public"],
)
"""

_CONVERTED = """\
load("{defs}", "project_layer")

exports_files(["layer.tar"])

project_layer(
    name = "layer",
    built = {built},
    layer = "layer.tar",
    toolchain = "{toolchain}",
    visibility = ["//visibility:public"],
)
"""

def _cmake_project_impl(rctx):
    environment = _path(rctx, rctx.attr.environment).dirname
    for context in ["narrowed.tar", "complete.tar"]:
        _image(rctx, "convert", {
            "context": str(_path(rctx, rctx.attr.context.same_package_label(context))),
            "converter": str(_path(rctx, rctx.attr._converter)),
            "copies": [json.decode(c) for c in rctx.attr.copies],
            "layers": _paths(rctx, rctx.attr.layers),
            "links": str(environment.get_child("links.json")),
            "ninja": str(_path(rctx, rctx.attr._ninja)),
            "output": "_image",
            "rootfs": str(environment.get_child("rootfs")),
            "steps": [json.decode(s) for s in rctx.attr.steps],
        })
        if not rctx.path("_image/refused.json").exists:
            break
        refusal = json.decode(rctx.read("_image/refused.json"))

        # Other than this, it isn't because of a source file without content.
        if refusal["code"] != "command-failed" or context == "complete.tar":
            # buildifier: disable=print
            print("{} runs as a whole: {}".format(rctx.name, refusal["message"]))
            rctx.file("_image/BUILD.bazel", _REFUSED.format(
                code = refusal["code"],
                message = refusal["message"].replace("\n", "\n#     "),
                whole = rctx.attr.whole,
            ))
            return
        rctx.delete("_image")

    directory = _context(rctx)
    for path, source in json.decode(rctx.read("_image/sources.json")).items():
        rctx.symlink(directory.get_child(*source.split("/")), path)
    built = {}
    for path, file in json.decode(rctx.read("_image/built.json")).items():
        built.setdefault(file["label"], []).append({"mode": file["mode"], "path": path})

    # What the converter writes replaces files of the project.
    result = rctx.execute(["cp", "-r", "--remove-destination", "_image/files/.", "."])
    if result.return_code != 0:
        fail(result.stderr)
    _use_canonical_names(rctx)
    rctx.file("_image/BUILD.bazel", _CONVERTED.format(
        built = json.encode_indent({k: json.encode(v) for k, v in built.items()}, prefix = "    ", indent = "    "),
        defs = Label("//:defs.bzl"),
        toolchain = rctx.attr.environment.same_package_label("toolchain"),
    ))

_USED = {
    "@bazel_skylib//": Label("@bazel_skylib//:BUILD"),
    "@rules_cc//": Label("@rules_cc//:BUILD"),
    "@rules_pkg//": Label("@rules_pkg//:BUILD"),
}

def _use_canonical_names(rctx):
    """Lets targets use modules that the main one doesn't depend on."""
    result = rctx.execute(["find", "_image/files", "-name", "BUILD.bazel", "-o", "-name", "*.bzl"])
    for path in result.stdout.splitlines():
        path = path.removeprefix("_image/files/")
        text = rctx.read(path)
        for name, label in _USED.items():
            text = text.replace("\"" + name, "\"@@{}//".format(label.repo_name))
        rctx.file(path, text)

cmake_project = repository_rule(
    implementation = _cmake_project_impl,
    doc = "Targets for what commands build using CMake, and _image:layer, which has the results.",
    attrs = {
        "context": attr.label(),
        "copies": attr.string_list(doc = "What each COPY instruction does."),
        "dockerfile": attr.label(),
        "environment": attr.label(),
        "layers": attr.label_list(),
        "steps": attr.string_list(doc = "The commands."),
        "whole": attr.label(doc = "What to use if the project can't be converted."),
        "_converter": attr.label(default = "@dockerfile_tools//:bin/convert-element-cmake"),
        "_ninja": attr.label(default = "@dockerfile_tools//:bin/ninja"),
    },
)
