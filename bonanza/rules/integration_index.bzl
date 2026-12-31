"""Actions for the integration commands of an image."""

def _run(ctx, arguments, inputs, outputs, mnemonic):
    ctx.actions.run(
        arguments = arguments,
        executable = ctx.executable.program,
        inputs = inputs,
        mnemonic = mnemonic,
        outputs = outputs,
    )
    return [DefaultInfo(files = depset(outputs))]

def _integration_index_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    return _run(
        ctx,
        [ctx.file.spec.path, output.path],
        [ctx.file.spec] + ctx.files.inputs + ctx.files.elements + ctx.files.rootfs,
        [output],
        "IntegrationIndex",
    )

def _program(name):
    return attr.label(allow_single_file = True, cfg = "exec", executable = True, mandatory = True, doc = "The program {}.".format(name))

integration_index = rule(
    implementation = _integration_index_impl,
    doc = """The output of commands that create an index of what is in an image, as an artifact.

An edit only repeats this if it changes a file that these read, or a program that they run.""",
    attrs = {
        "elements": attr.label_list(allow_files = True, doc = "Artifacts of elements that have the programs, or what needs to be built."),
        "inputs": attr.label_list(allow_files = True, doc = "Other files that they read."),
        "program": _program("create-index"),
        "rootfs": attr.label(allow_files = True, mandatory = True, doc = "What that uses if there are no user namespaces."),
        "spec": attr.label(allow_single_file = True, mandatory = True, doc = "What to run, in the format of cmd/create-index."),
    },
)

def _integration_comparison_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + ".json")
    return _run(
        ctx,
        [ctx.file.image.path, ctx.file.artifact.path, output.path] + [f.path for f in ctx.files.indexes],
        [ctx.file.image, ctx.file.artifact] + ctx.files.created + ctx.files.indexes,
        [output],
        "IntegrationComparison",
    )

integration_comparison = rule(
    implementation = _integration_comparison_impl,
    doc = "How an image that has the output of these actions would differ from one that runs all commands.",
    attrs = {
        "artifact": attr.label(allow_single_file = True, mandatory = True, doc = "The latter. This builds all elements in there."),
        "created": attr.label_list(allow_files = True, doc = "Files that commands created which didn't need an action."),
        "image": attr.label(allow_single_file = True, mandatory = True, doc = "What the former consists of, as cmd/convert-integration describes."),
        "indexes": attr.label_list(doc = "The integration_index() targets."),
        "program": _program("compare-image"),
    },
)
