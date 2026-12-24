"""The action that builds a BuildStream element."""

# The workers need to provide nothing but a shell.
_COMMAND = """\
set -eu
rootfs=$1
driver=$2
shift 2
lib="$rootfs/root/usr/lib/x86_64-linux-gnu"
exec env PYTHONHOME="$rootfs/root/usr" PYTHONDONTWRITEBYTECODE=1 \
    "$lib/ld-linux-x86-64.so.2" --library-path "$lib" "$rootfs/root/usr/bin/python3.12" "$driver" "$@"
"""

def _bst_element_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name + ".artifact")

    # Bonanza does not provide ctx.files for attributes with allow_single_file.
    inputs = [ctx.file.element, ctx.file._driver, ctx.file._namespaces] + ctx.files._rootfs + ctx.files.modules
    inputs += [f for f in [ctx.file.sources, ctx.file.project] if f]
    arguments = ctx.actions.args()
    arguments.add(ctx.file._enter.dirname)
    arguments.add(ctx.file._driver)
    arguments.add(ctx.file.element)
    arguments.add(ctx.file.sources.path if ctx.file.sources else "none")
    arguments.add(ctx.file.project.path if ctx.file.project else "none")
    arguments.add(ctx.file._enter.dirname)
    arguments.add(output.path)
    for target, name in ctx.attr.dependencies.items():
        artifact = target[DefaultInfo].files.to_list()[0]
        inputs.append(artifact)
        arguments.add("{}={}".format(name, artifact.path))
    ctx.actions.run_shell(
        command = _COMMAND,
        arguments = [arguments],
        inputs = inputs,
        outputs = [output],
        mnemonic = "BstElement",
    )
    return DefaultInfo(files = depset([output]))

bst_element = rule(
    implementation = _bst_element_impl,
    attrs = {
        "dependencies": attr.label_keyed_string_dict(
            doc = "All elements to stage, and the names that the element refers to them by.",
        ),
        "element": attr.label(allow_single_file = [".json"], mandatory = True),
        "modules": attr.label_list(
            allow_files = [".py"],
            doc = "Parts of the driver that only some elements need.",
        ),
        "project": attr.label(allow_single_file = True),
        "sources": attr.label(allow_single_file = True),
        "_driver": attr.label(allow_single_file = True, default = "//:build_element.py"),
        "_enter": attr.label(allow_single_file = True, default = "@ubuntu_rootfs//:enter.sh"),
        "_namespaces": attr.label(allow_single_file = True, default = "//:namespaces.py"),
        "_rootfs": attr.label(default = "@ubuntu_rootfs//:rootfs"),
    },
)
