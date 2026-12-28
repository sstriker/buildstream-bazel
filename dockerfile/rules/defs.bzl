"""Rules for the instructions of a Dockerfile."""

ImageInfo = provider(
    doc = "A file system that consists of layers.",
    fields = {"layers": "Depset of structs with an archive and its index, in the order in which they apply."},
)

_TOOLS = {
    "_tool": attr.label(
        allow_single_file = True,
        cfg = "exec",
        default = "@dockerfile_tools//:bin/image-tool",
        executable = True,
    ),
}

def _run(ctx, operation, options, inputs, output, mnemonic):
    """Runs image-tool."""
    file = ctx.actions.declare_file(output.basename + ".json", sibling = output)
    ctx.actions.write(file, json.encode(options | {"output": output.path}))
    ctx.actions.run(
        arguments = [operation, file.path],
        executable = ctx.executable._tool,
        inputs = [file] + inputs,
        mnemonic = mnemonic,
        outputs = [output],
        progress_message = "%s %%{label}" % mnemonic,
    )

def _layers(base):
    return base[ImageInfo].layers.to_list() if base else []

def _paths(layers):
    return [{"archive": l.archive.path, "index": l.index.path} for l in layers]

def _files(layers):
    return [f for l in layers for f in (l.archive, l.index)]

def _providers(ctx, archives):
    """Returns those for a file system with layers on top of the base."""
    layers = []
    for i, archive in enumerate(archives):
        # Avoids having to read archives to find out what they have.
        index = ctx.actions.declare_file("{}.{}.index".format(ctx.label.name, i))
        _run(ctx, "index", {"layers": [archive.path]}, [archive], index, "ImageIndex")
        layers.append(struct(archive = archive, index = index))
    base = [ctx.attr.base[ImageInfo].layers] if ctx.attr.base else []
    return [
        DefaultInfo(files = depset(archives)),
        ImageInfo(layers = depset(layers, order = "postorder", transitive = base)),
    ]

_BASE = {"base": attr.label(doc = "What it gets added to.", providers = [ImageInfo])}

def _image_layers_impl(ctx):
    return _providers(ctx, ctx.files.layers)

image_layers = rule(
    implementation = _image_layers_impl,
    doc = "Layers that exist already.",
    attrs = _TOOLS | _BASE | {"layers": attr.label_list(allow_files = [".tar"])},
)

def _image_run_impl(ctx):
    layers = _layers(ctx.attr.base)
    output = ctx.actions.declare_file(ctx.label.name + ".tar")
    _run(ctx, "run", {
        "layers": [l.archive.path for l in layers],
        "packages": [f.path for f in ctx.files.packages] if ctx.attr.packages else None,
        "step": {
            "args": ctx.attr.args_,
            "directory": ctx.attr.directory,
            "env": ctx.attr.env_,
            "temporary": ctx.attr.temporary,
            "user": ctx.attr.user,
        },
    }, [l.archive for l in layers] + ctx.files.packages, output, "ImageRun")
    return _providers(ctx, [output])

_image_run = rule(
    implementation = _image_run_impl,
    attrs = _TOOLS | _BASE | {
        "args_": attr.string_list(),
        "directory": attr.string(),
        "env_": attr.string_list(),
        "packages": attr.label(),
        "temporary": attr.string_list(),
        "user": attr.string(),
    },
)

def image_run(name, args, env = [], **kwargs):
    """Runs a command, which can't access the network.

    Args:
      name: Name of the target.
      args: The command.
      env: Variables, as <name>=<value>.
      **kwargs: Others are base, directory, packages to install instead of
        running the command, temporary directories, and the user that owns what
        the command creates.
    """
    _image_run(name = name, args_ = args, env_ = env, **kwargs)

def _image_copy_impl(ctx):
    layers = _layers(ctx.attr.base)
    sources = {name: _layers(target) for target, name in ctx.attr.sources.items()}
    context, prefix = {}, ctx.label.package + "/"
    for file in ctx.files.context:
        context[file.short_path.removeprefix(prefix)] = file.path
    output = ctx.actions.declare_file(ctx.label.name + ".tar")
    _run(ctx, "copy", {
        "actions": json.decode(ctx.attr.actions),
        "context": context,
        "layers": _paths(layers),
        "sources": {name: _paths(s) for name, s in sources.items()},
    }, _files(layers) + [f for s in sources.values() for f in _files(s)] + ctx.files.context, output, "ImageCopy")
    return _providers(ctx, [output])

image_copy = rule(
    implementation = _image_copy_impl,
    doc = "Files from the build context or from another file system.",
    attrs = _TOOLS | _BASE | {
        "actions": attr.string(doc = "As in internal/graph/graph.go."),
        "context": attr.label(allow_files = True),
        "sources": attr.label_keyed_string_dict(doc = "The names that actions refer to these by.", providers = [ImageInfo]),
    },
)

def _use_toolchain_impl(settings, attr):
    toolchain = str(attr.toolchain)
    extra = settings["//command_line_option:extra_toolchains"]
    return {"//command_line_option:extra_toolchains": [t for t in extra if t != toolchain] + [toolchain]}

_use_toolchain = transition(
    implementation = _use_toolchain_impl,
    inputs = ["//command_line_option:extra_toolchains"],
    outputs = ["//command_line_option:extra_toolchains"],
)

def _artifact(target):
    executable = target[DefaultInfo].files_to_run.executable
    if executable:
        return executable
    libraries = [f for f in target[DefaultInfo].files.to_list() if f.extension == "a"]
    for f in libraries:
        if not f.basename.endswith(".pic.a"):
            return f
    if not libraries:
        fail("{} is neither a program nor a static library".format(target.label))
    return libraries[0]

def _project_layer_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + "_linked.tar")
    files, inputs = {}, [ctx.file.layer]
    for target, places in ctx.attr.built.items():
        file = _artifact(target)
        inputs.append(file)
        for place in json.decode(places):
            files[place["path"]] = {"mode": place["mode"], "path": file.path}
    _run(ctx, "link", {"files": files, "layers": [ctx.file.layer.path]}, inputs, output, "ImageLink")
    return [DefaultInfo(files = depset([output]))]

project_layer = rule(
    implementation = _project_layer_impl,
    doc = "Adds what a converted project builds to what its commands create otherwise.",
    attrs = _TOOLS | {
        "built": attr.label_keyed_string_dict(
            cfg = _use_toolchain,
            doc = "Where targets are in the image, as JSON.",
        ),
        "layer": attr.label(allow_single_file = [".tar"]),
        "toolchain": attr.label(cfg = "exec", doc = "That of the image that has the compiler."),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
)

def _oci_image_impl(ctx):
    layers = _layers(ctx.attr.base)
    archives = [l.archive for l in layers]
    config = ctx.actions.declare_file(ctx.label.name + ".config.json")
    ctx.actions.write(config, ctx.attr.config)
    output = ctx.actions.declare_file(ctx.label.name + ".tar")
    _run(ctx, "oci", {
        "config": config.path,
        "layers": [a.path for a in archives],
        "name": ctx.attr.tag,
    }, archives + [config], output, "ImageArchive")
    return [DefaultInfo(files = depset([output])), ctx.attr.base[ImageInfo]]

oci_image = rule(
    implementation = _oci_image_impl,
    doc = "An archive with the image, for docker load and tools that support images of the OCI.",
    attrs = _TOOLS | _BASE | {
        "config": attr.string(doc = "The configuration of the image, as JSON."),
        "tag": attr.string(),
    },
)
