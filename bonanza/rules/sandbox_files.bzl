"""The sandbox of an element, with artifacts that actions create."""

def _sandbox_files_impl(ctx):
    inputs, artifacts = [], {}
    for target, name in ctx.attr.artifacts.items():
        artifact = target[DefaultInfo].files.to_list()[0]
        artifacts[name] = artifact.path
        inputs.append(artifact)
    sandbox = ctx.actions.declare_file("sandbox.json")
    ctx.actions.write(sandbox, json.encode({
        "artifacts": artifacts,
        "environment": json.decode(ctx.attr.environment),
        "layout": json.decode(ctx.attr.layout),
    }))
    return [DefaultInfo(files = depset([sandbox] + inputs + ctx.files.srcs))]

sandbox_files = rule(
    implementation = _sandbox_files_impl,
    doc = "Everything that the enter.sh of an element_sandbox() uses. That finds it by the name of sandbox.json.",
    attrs = {
        "artifacts": attr.label_keyed_string_dict(allow_files = True, mandatory = True, doc = "Artifacts and interfaces, with names of elements."),
        "environment": attr.string(mandatory = True, doc = "Variables to set, as a JSON object."),
        "layout": attr.string(mandatory = True, doc = "Where to stage these, in the format of resolve.py."),
        "srcs": attr.label_list(allow_files = True, doc = "What else it uses."),
    },
)
