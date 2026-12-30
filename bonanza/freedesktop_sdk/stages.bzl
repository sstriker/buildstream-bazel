"""The compilers that a project uses while it builds itself.

freedesktop-sdk starts from a binary seed, whose compiler builds one for a C library that
does not exist yet, and so on. Converted elements use the same compiler as their own
commands do. Which one that is gets found out once something needs it: see
element_compiler() in bonanza_rules. Its result is the "compiler" that functions in here
have as an argument.

Compilers are named after an element that uses them, as those are known without building
anything. So there is a toolchain for each element that builds something, but most of
these never get used.
"""

load("@bst_settings//:settings.bzl", "RUST_COMPILER", "RUST_COMPILER_PARTS", "STAGES", "WHOLE_ELEMENTS")

def stages():
    """Returns the names of the compilers that there could be, by the element that they are named after."""
    return STAGES

def is_built_whole(name):
    """Returns whether not to try to convert an element without building it."""
    return name in WHOLE_ELEMENTS or name == RUST_COMPILER

def is_toolchain(compiler, name, reads):
    """Returns whether the toolchain of an element has what another element provides.

    Args:
      compiler: The compiler of the element.
      name: The name of the other element.
      reads: The files of that which the element uses.
    """
    if name == RUST_COMPILER:
        return True
    if compiler["parts"].get(name, False):
        # Some programs use the libraries of Binutils.
        return not [r for r in reads if "/include/" in r]
    return name in compiler["parts"]

def rust_layout(element):
    """Returns the part of an element's sandbox that is the Rust compiler, or None if it has none."""
    if not any([RUST_COMPILER in names for _, names in element["layout"]]):
        return None
    return [
        [location, [name for name in names if name.rpartition("/")[2].removesuffix(".bst") in RUST_COMPILER_PARTS]]
        for location, names in element["layout"]
    ]
