"""Results of conversions by actions, for repositories.

Rules like cc_library() have to be there before any action runs. Without these, each
conversion is a command of a repository rule. Such a command can't use what targets build, so
elements whose programs or libraries it runs get built as a whole. With these, actions do
so, see described_element(). Edits of code don't affect them.

Bazel loads everything before it runs actions. So there, these are of a build before this
one, and update-descriptions stored them. Bonanza lets repository rules refer to the output of
actions, so that a single build suffices.
"""

_COPY = """cp -RL "$0" "$1" && find "$1" -type f -exec sha256sum {} + | LC_ALL=C sort | sha256sum"""

def _check(rctx, directory):
    """Fails if the description isn't one of the element as it is now."""
    stored = json.decode(rctx.read("{}/made_from.json".format(directory)))
    if stored != {"element": json.decode(rctx.attr.made_from), "sources": rctx.read(rctx.attr.digest)}:
        fail("How to build {} changed since it got converted. Update its description with update-descriptions.".format(rctx.attr.element))

def _stored_description_impl(rctx):
    if rctx.attr.description:
        # Bonanza runs the action at this point.
        directory = str(rctx.path(rctx.attr.description))
    else:
        directory = "{}/{}".format(rctx.path(rctx.attr.index).realpath.dirname, rctx.attr.element)
    if rctx.attr.digest:
        _check(rctx, directory)

    # This gets evaluated for each edit of any description, but rules that use it only if its
    # contents change. For that, it can't refer to the originals.
    source = "{}/{}".format(directory, rctx.attr.part)

    # Bonanza finds out by itself what commands read.
    if hasattr(rctx, "watch_tree") and rctx.path(source).is_dir:
        rctx.watch_tree(source)
    elif hasattr(rctx, "watch"):
        rctx.watch(source)
    result = rctx.execute(["sh", "-c", _COPY, source, rctx.attr.part])
    if result.return_code != 0:
        fail("Failed to copy the description of {}:\n{}".format(rctx.attr.element, result.stderr))

    # Bazel evaluates rules that use this again if the file that their label is of changes.
    rctx.file("BUILD.bazel", """exports_files(["{}"], visibility = ["//visibility:public"])\n\n# {}\n""".format(
        rctx.attr.part,
        result.stdout.split(" ")[0],
    ))

stored_description = repository_rule(
    implementation = _stored_description_impl,
    doc = "Takes the place of an introspected_element() or inspected_compiler().",
    attrs = {
        "description": attr.label(doc = "The described_element(), if it is part of the same build. Only Bonanza can do that."),
        "digest": attr.label(doc = "The digest of narrowed_sources() to compare with that of the description, if this is to fail if it's out of date."),
        "element": attr.string(mandatory = True, doc = "The element without .bst, such as components/libpng."),
        "index": attr.label(doc = "The file index.json that update-descriptions wrote, if it is of an earlier one."),
        "made_from": attr.string(doc = "The element as it is now, to compare as well."),
        "part": attr.string(mandatory = True, doc = "Which part of it to copy.", values = ["compiler.json", "introspection"]),
    },
)
