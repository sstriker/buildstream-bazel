"""The compilers that a project uses while it builds itself.

freedesktop-sdk starts from a binary seed, whose compiler builds one for a C library that
does not exist yet, and so on. Every element thereby has a stage: that of the last compiler
which is in its sandbox. Converted elements use that same compiler.

The settings of the project have these compilers. update_toolchains.py found out about them
by asking these. Nothing recognizes the one for Rust yet.
"""

load("@bst_settings//:settings.bzl", "COMPILER_ELEMENTS", "RUST_COMPILER", "RUST_COMPILER_PARTS", "TOOLCHAINS")

# Some have the same files as another one, so there is no need for both.
STAGES = [t["name"] for t in TOOLCHAINS if "same_as" not in t]

# Stages whose compiler has no C library yet, as they only build that.
STAGES_WITHOUT_LIBC = [t["name"] for t in TOOLCHAINS if not t["links"]]

def _names(element):
    return {name: None for _, names in element["layout"] for name in names}

def _toolchain_of(element):
    """Returns the last toolchain of which all parts are in the sandbox of an element, or None."""
    names = _names(element)
    result = None
    for toolchain in TOOLCHAINS:
        if [name for name in toolchain["providers"] if name not in names]:
            continue

        # These are in the order in which they build each other. One that has more is
        # the same compiler, with a C library.
        if not result or (toolchain["depth"], len(toolchain["providers"])) > (result["depth"], len(result["providers"])):
            result = toolchain
    return result

def stage_of(element):
    """Returns the stage of an element's compiler, or None if it has none."""
    toolchain = _toolchain_of(element)
    if toolchain:
        return toolchain.get("same_as", toolchain["name"])

    # Otherwise this would go unnoticed, as the compiler of the rootfs would get used.
    names = _names(element)
    for known in TOOLCHAINS:
        if not [name for name in known["driver_providers"] if name not in names]:
            fail("{} is in a sandbox without {}. Run update_toolchains.py.".format(
                known["name"],
                ", ".join([name for name in known["providers"] if name not in names]),
            ))
    return None

def is_toolchain(name, reads):
    """Returns whether a stage's toolchain has what an element provides.

    Args:
      name: The name of the element.
      reads: The files of the element that got used.
    """
    if _is_rust(name):
        return True
    if COMPILER_ELEMENTS.get(name, False):
        # Some programs use the libraries of Binutils.
        return not [r for r in reads if "/include/" in r]
    return name in COMPILER_ELEMENTS

def compiler_layouts(elements):
    """Returns the part of a sandbox that is a compiler, by stage.

    Args:
      elements: All elements that build something.
    """
    result = {}
    for element in elements:
        toolchain = _toolchain_of(element)
        if toolchain and "same_as" not in toolchain and toolchain["name"] not in result:
            result[toolchain["name"]] = [
                [location, [name for name in names if name in toolchain["providers"]]]
                for location, names in element["layout"]
            ]
    return result

def stage_languages(stage):
    """Returns the languages that the compiler of a stage can link programs of."""
    return [t["links"] for t in TOOLCHAINS if t["name"] == stage][0]

def rust_layout(element):
    """Returns the part of an element's sandbox that is the Rust compiler, or None if it has none."""
    if not any([RUST_COMPILER in names for _, names in element["layout"]]):
        return None
    return [
        [location, [name for name in names if name.rpartition("/")[2].removesuffix(".bst") in RUST_COMPILER_PARTS]]
        for location, names in element["layout"]
    ]

def _is_rust(name):
    return name == RUST_COMPILER
